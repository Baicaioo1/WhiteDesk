//go:build windows && amd64

package win

import (
	"errors"
	"fmt"
	"log"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	d3d11CPUAccessWrite          = 0x10000
	d3d11MapWrite                = 2
	dxgiUsageRenderTargetOutput  = 0x20
	dxgiSwapEffectFlipSequential = 3
	dxgiSwapEffectFlipDiscard    = 4
	dxgiSwapChainFlagTearing     = 0x0800
	dxgiPresentAllowTearing      = 0x0200
	dxgiMWANoWindowChanges       = 1
	dxgiMWANoAltEnter            = 2
	vtFactoryMakeWinAssoc        = 8

	swpNoActNoZAsync   = SWP_NOMOVE | SWP_NOZORDER | SWP_NOOWNERZORDER | 0x0010 /*SWP_NOACTIVATE*/ | 0x4000 /*SWP_ASYNCWINDOWPOS*/
	wsExNoParentNotify = 0x00000004
)

var (
	pPeekMessageW    = user32.NewProc("PeekMessageW")
	pShowWindowAsync = user32.NewProc("ShowWindowAsync")

	d3dSurfOnce sync.Once
	d3dSurfProc = syscall.NewCallback(func(hwnd, msg, w, l uintptr) uintptr {
		if uint32(msg) == WM_ERASEBKGND {
			return 1
		}
		if uint32(msg) == 0x0084 { // WM_NCHITTEST -> HTTRANSPARENT (-1)
			return ^uintptr(0)
		}
		return DefWindowProc(hwnd, uint32(msg), w, l)
	})
)

type dxgiSwapChainDesc1 struct {
	Width       uint32
	Height      uint32
	Format      uint32
	Stereo      int32
	SampleCount uint32
	SampleQual  uint32
	BufferUsage uint32
	BufferCount uint32
	Scaling     uint32
	SwapEffect  uint32
	AlphaMode   uint32
	Flags       uint32
}

type gpuCmd struct {
	cfgW, cfgH int
	au         []byte
	reply      chan gpuReply
}

type gpuReply struct {
	decMs   float64
	paintMs float64
	err     error
}

// H264View runs ALL GPU operations (D3D11Device, DXVA MFT hardware decode,
// VideoProcessor BT.709->sRGB conversion, and tearing-enabled SwapChain::Present)
// on ONE dedicated OS thread. Single-thread D3D11 ownership completely eliminates
// driver locks between IMFDXGIDeviceManager and ID3D11VideoContext, and never
// blocks or contends with the main Win32 UI thread.
type H264View struct {
	parentHwnd uintptr
	childHwnd  atomic.Uintptr

	closing   atomic.Bool
	visible   atomic.Bool
	hasFrame  atomic.Bool
	needRepnt atomic.Bool
	targetW   atomic.Int32
	targetH   atomic.Int32

	cmdCh chan gpuCmd
	done  chan struct{}

	// All fields below are owned exclusively by gpuThread (zero mutex needed!).
	device       unsafe.Pointer
	ctx          unsafe.Pointer
	swap         unsafe.Pointer
	rtv          unsafe.Pointer
	backTex      unsafe.Pointer
	swapW        int
	swapH        int
	swapBufCount uint32
	swapFlags    uint32
	presentFlags uint32

	devMgr    unsafe.Pointer
	devHandle uintptr
	mft       unsafe.Pointer
	codec     unsafe.Pointer
	inID      uint32
	outID     uint32
	provOut   bool
	outSize   uint32
	hwDec     bool
	w, h      int
	decW      int
	decH      int
	frameTex  unsafe.Pointer
	swNV12    unsafe.Pointer
	swStage   unsafe.Pointer
	shdr      *shaderNV12Renderer
	vpDec     *videoProcessor
	vpScale   *videoProcessor
	pts       int64
}

// NewH264View creates the child surface, D3D11 device, and swap chain directly
// on the calling UI thread (avoiding cross-thread CreateWindow(WS_CHILD) /
// CreateSwapChainForHwnd SendMessage deadlocks!), then hands exclusive GPU
// ownership to a dedicated background OS thread for decoding & presentation.
func NewH264View(parentHwnd uintptr) (*H264View, error) {
	if err := initMF(); err != nil {
		return nil, err
	}
	d3dSurfOnce.Do(func() {
		RegisterClass("WhiteDeskD3DSurface", d3dSurfProc, 0, GetStockObject(BLACK_BRUSH))
	})
	cr := ClientRect(parentHwnd)
	cw, ch := max(64, int(cr.Right)), max(64, int(cr.Bottom))

	child := CreateWindow(wsExNoParentNotify, "WhiteDeskD3DSurface", "", WS_CHILD|WS_VISIBLE|WS_DISABLED, 0, 0, cw, ch, parentHwnd, 0)
	if child == 0 {
		return nil, errors.New("create D3D child window failed")
	}

	v := &H264View{
		parentHwnd: parentHwnd,
		cmdCh:      make(chan gpuCmd, 4),
		done:       make(chan struct{}),
	}
	v.childHwnd.Store(child)
	v.visible.Store(true)
	v.targetW.Store(int32(cw))
	v.targetH.Store(int32(ch))

	flags := uintptr(0x20 | 0x800) // BGRA_SUPPORT | VIDEO_SUPPORT
	hr, _, _ := pD3D11CreateDevice.Call(0, 1, 0, flags, 0, 0, 7,
		uintptr(unsafe.Pointer(&v.device)), 0, uintptr(unsafe.Pointer(&v.ctx)))
	if failed(hr) {
		hr, _, _ = pD3D11CreateDevice.Call(0, 1, 0, 0x20, 0, 0, 7,
			uintptr(unsafe.Pointer(&v.device)), 0, uintptr(unsafe.Pointer(&v.ctx)))
		if failed(hr) {
			DestroyWindow(child)
			return nil, fmt.Errorf("D3D11CreateDevice: %#x", uint32(hr))
		}
	}
	enableMultithread(v.device)
	tuneLowLatencyDXGIDevice(v.device)

	if err := v.initSwapChain(child, cw, ch); err != nil {
		release(&v.ctx)
		release(&v.device)
		DestroyWindow(child)
		return nil, err
	}

	go v.gpuThread()
	return v, nil
}

func (v *H264View) gpuThread() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(v.done)
	defer func() {
		if r := recover(); r != nil {
			log.Printf("viewer gpuThread panic: %v\n%s", r, debug.Stack())
		}
	}()

	ticker := time.NewTicker(16 * time.Millisecond)
	defer ticker.Stop()

	for !v.closing.Load() {
		select {
		case cmd := <-v.cmdCh:
			if v.closing.Load() {
				if cmd.reply != nil {
					cmd.reply <- gpuReply{err: errors.New("closing")}
				}
				continue
			}
			var rep gpuReply
			if cmd.cfgW > 0 && cmd.cfgH > 0 {
				rep.err = v.configureOnThread(cmd.cfgW, cmd.cfgH)
			} else if len(cmd.au) > 0 {
				// If a newer frame is already waiting in cmdCh, still decode this
				// P-frame to keep reference frames valid, but skip Present so only
				// the freshest frame hits the screen with zero trailing lag!
				skipPresent := len(v.cmdCh) > 0
				rep.decMs, rep.paintMs, rep.err = v.decodeAndPresentOnThread(cmd.au, skipPresent)
			}
			if cmd.reply != nil {
				cmd.reply <- rep
			}
		case <-ticker.C:
			if v.needRepnt.Swap(false) {
				v.presentOnThread()
			}
		}
	}

	v.closeDecoderOnThread()
	if v.vpScale != nil {
		v.vpScale.close()
		v.vpScale = nil
	}
	release(&v.rtv)
	release(&v.backTex)
	release(&v.swap)
	release(&v.ctx)
	release(&v.device)
}

func (v *H264View) initSwapChain(hwnd uintptr, w, h int) error {
	dxgiDev := qi(v.device, &iidIDXGIDevice)
	if dxgiDev == nil {
		return errors.New("no IDXGIDevice")
	}
	defer release(&dxgiDev)
	var adapter unsafe.Pointer
	if failed(comCall(dxgiDev, vtDXGIDeviceGetAdapter, uintptr(unsafe.Pointer(&adapter)))) || adapter == nil {
		return errors.New("GetAdapter failed")
	}
	defer release(&adapter)
	var factory unsafe.Pointer
	if failed(comCall(adapter, vtDXGIObjectGetParent, uintptr(unsafe.Pointer(&iidIDXGIFactory2)), uintptr(unsafe.Pointer(&factory)))) || factory == nil {
		return errors.New("IDXGIFactory2 not supported")
	}
	defer release(&factory)

	// Use double-buffered DXGI_SWAP_EFFECT_FLIP_DISCARD with Present(0, 0):
	// strictly 1 front + 1 back buffer eliminates multi-frame flip queue lag
	// and cadence beat judder while avoiding mid-scanout tearing!
	v.swapFlags = 0
	v.presentFlags = 0
	v.swapBufCount = 2

	scd := dxgiSwapChainDesc1{
		Width: uint32(w), Height: uint32(h), Format: dxgiFormatBGRA,
		SampleCount: 1, BufferUsage: dxgiUsageRenderTargetOutput, BufferCount: v.swapBufCount,
		Scaling: 0, SwapEffect: dxgiSwapEffectFlipDiscard, AlphaMode: 0, Flags: 0,
	}
	hr := comCall(factory, vtFactory2CreateSwapChainHwnd, uintptr(v.device), hwnd, uintptr(unsafe.Pointer(&scd)), 0, 0, uintptr(unsafe.Pointer(&v.swap)))
	if failed(hr) {
		v.swapBufCount = 2
		scd.BufferCount = 2
		hr = comCall(factory, vtFactory2CreateSwapChainHwnd, uintptr(v.device), hwnd, uintptr(unsafe.Pointer(&scd)), 0, 0, uintptr(unsafe.Pointer(&v.swap)))
	}
	if failed(hr) {
		scd.SwapEffect = dxgiSwapEffectFlipSequential
		hr = comCall(factory, vtFactory2CreateSwapChainHwnd, uintptr(v.device), hwnd, uintptr(unsafe.Pointer(&scd)), 0, 0, uintptr(unsafe.Pointer(&v.swap)))
		if failed(hr) {
			runtime.KeepAlive(scd)
			return fmt.Errorf("CreateSwapChainForHwnd: %#x", uint32(hr))
		}
	}
	runtime.KeepAlive(scd)
	comCall(factory, vtFactoryMakeWinAssoc, hwnd, dxgiMWANoWindowChanges|dxgiMWANoAltEnter)
	v.swapW, v.swapH = w, h
	return v.createBackBufferView()
}

func (v *H264View) createBackBufferView() error {
	release(&v.rtv)
	release(&v.backTex)
	if failed(comCall(v.swap, vtSwapChainGetBuffer, 0, uintptr(unsafe.Pointer(&iidID3D11Texture2)), uintptr(unsafe.Pointer(&v.backTex)))) {
		return errors.New("SwapChain GetBuffer failed")
	}
	if failed(comCall(v.device, vtDeviceCreateRenderTargetView, uintptr(v.backTex), 0, uintptr(unsafe.Pointer(&v.rtv)))) {
		return errors.New("CreateRenderTargetView failed")
	}
	return nil
}

// Resize asynchronously resizes the D3D11 child surface at (0,0).
func (v *H264View) Resize(cw, ch int) {
	v.SetBounds(0, 0, cw, ch)
}

// SetBounds moves and resizes the D3D11 child surface without blocking the UI thread.
func (v *H264View) SetBounds(x, y, cw, ch int) {
	if cw <= 0 || ch <= 0 {
		return
	}
	v.targetW.Store(int32(cw))
	v.targetH.Store(int32(ch))
	if h := v.childHwnd.Load(); h != 0 {
		const flags = SWP_NOZORDER | SWP_NOOWNERZORDER | 0x0010 /*SWP_NOACTIVATE*/ | 0x4000 /*SWP_ASYNCWINDOWPOS*/
		SetWindowPos(h, 0, x, y, cw, ch, flags)
	}
	v.needRepnt.Store(true)
}

// SetVisible shows or hides the D3D11 surface (e.g. when switching to GDI lossless mode).
func (v *H264View) SetVisible(on bool) {
	if v.visible.Swap(on) == on {
		return
	}
	if h := v.childHwnd.Load(); h != 0 {
		cmd := uintptr(SW_HIDE)
		if on {
			cmd = 8 // SW_SHOWNA
		}
		pShowWindowAsync.Call(h, cmd)
	}
	if on {
		v.needRepnt.Store(true)
	}
}

// HasFrame reports whether at least one H.264 frame has been decoded.
func (v *H264View) HasFrame() bool {
	return v.hasFrame.Load()
}

// Configure resets and initializes the H.264 decoder for a fresh encoder stream.
func (v *H264View) Configure(w, h int) error {
	if v.closing.Load() {
		return errors.New("closing")
	}
	rep := make(chan gpuReply, 1)
	select {
	case v.cmdCh <- gpuCmd{cfgW: w, cfgH: h, reply: rep}:
	case <-v.done:
		return errors.New("closed")
	case <-time.After(500 * time.Millisecond):
		return errors.New("configure timeout")
	}
	select {
	case r := <-rep:
		return r.err
	case <-v.done:
		return errors.New("closed")
	case <-time.After(1500 * time.Millisecond):
		return errors.New("configure wait timeout")
	}
}

// DecodeAndPresent submits an H.264 access unit to the dedicated GPU thread.
func (v *H264View) DecodeAndPresent(au []byte, _ bool) (decMs, paintMs float64, err error) {
	if v.closing.Load() || len(au) == 0 {
		return 0, 0, nil
	}
	v.SetVisible(true)
	cp := append([]byte(nil), au...)
	rep := make(chan gpuReply, 1)
	select {
	case v.cmdCh <- gpuCmd{au: cp, reply: rep}:
	case <-v.done:
		return 0, 0, errors.New("closed")
	case <-time.After(400 * time.Millisecond):
		return 0, 0, errors.New("gpu queue timeout")
	}
	select {
	case r := <-rep:
		return r.decMs, r.paintMs, r.err
	case <-v.done:
		return 0, 0, errors.New("closed")
	case <-time.After(500 * time.Millisecond):
		return 0, 0, errors.New("gpu decode timeout")
	}
}

func (v *H264View) configureOnThread(w, h int) error {
	w, h = w&^1, h&^1
	if w <= 0 || h <= 0 {
		return errors.New("invalid H.264 size")
	}
	// Always recreate decoder on Configure so a restarted host encoder
	// (after UAC / desktop switch / monitor change) starts with clean PTS & SPS!
	v.closeDecoderOnThread()
	v.w, v.h = w, h
	v.decW, v.decH = (w+15)&^15, (h+15)&^15
	v.pts = 0

	td := d3d11Texture2DDesc{
		Width: uint32(w), Height: uint32(h), MipLevels: 1, ArraySize: 1,
		Format: dxgiFormatBGRA, SampleCount: 1, Usage: d3d11UsageDefault,
		BindFlags: d3d11BindRenderTarget | d3d11BindShaderResource,
	}
	if failed(comCall(v.device, vtDeviceCreateTexture2D, uintptr(unsafe.Pointer(&td)), 0, uintptr(unsafe.Pointer(&v.frameTex)))) {
		return errors.New("create frame texture failed")
	}

	hr, _, _ := pCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidCMSH264DecoderMFT)),
		0, 1,
		uintptr(unsafe.Pointer(&iidIMFTransform)),
		uintptr(unsafe.Pointer(&v.mft)),
	)
	if failed(hr) || v.mft == nil {
		return fmt.Errorf("create H264 decoder MFT: %#x", uint32(hr))
	}

	v.codec = qi(v.mft, &iidICodecAPI)
	codecSetLowLatency(v.mft, v.codec)

	v.hwDec = false
	if pMFCreateDXGIDeviceManager.Find() == nil {
		var token uint32
		var mgr unsafe.Pointer
		if hr, _, _ := pMFCreateDXGIDeviceManager.Call(uintptr(unsafe.Pointer(&token)), uintptr(unsafe.Pointer(&mgr))); !failed(hr) && mgr != nil {
			if !failed(comCall(mgr, vtDXGIMgrResetDevice, uintptr(v.device), uintptr(token))) {
				if !failed(comCall(v.mft, vtMFTProcessMessage, mftMessageSetD3DManager, uintptr(mgr))) {
					v.devMgr = mgr
					v.hwDec = true
					var dh uintptr
					if !failed(comCall(mgr, vtDXGIMgrOpenDeviceHandle, uintptr(unsafe.Pointer(&dh)))) {
						v.devHandle = dh
					}
				}
			}
			if !v.hwDec {
				release(&mgr)
			}
		}
	}

	if failed(comCall(v.mft, vtMFTGetStreamIDs, 1, uintptr(unsafe.Pointer(&v.inID)), 1, uintptr(unsafe.Pointer(&v.outID)))) {
		v.inID, v.outID = 0, 0
	}

	var inMT unsafe.Pointer
	pMFCreateMediaType.Call(uintptr(unsafe.Pointer(&inMT)))
	defer release(&inMT)
	attrSetGUID(inMT, &mfMTMajorType, &mfMediaTypeVideo)
	attrSetGUID(inMT, &mfMTSubtype, &mfVideoFormatH264)
	attrSetUINT32(inMT, &mfMTInterlaceMode, 2)
	attrSetUINT64(inMT, &mfMTFrameSize, pack2U32(uint32(w), uint32(h)))
	attrSetUINT64(inMT, &mfMTFrameRate, pack2U32(60, 1))
	attrSetUINT64(inMT, &mfMTPixelAspectRatio, pack2U32(1, 1))
	if hr := comCall(v.mft, vtMFTSetInputType, uintptr(v.inID), uintptr(inMT), 0); failed(hr) {
		return fmt.Errorf("decoder SetInputType: %#x", uint32(hr))
	}

	if err := v.selectNV12Output(); err != nil {
		return err
	}
	// Re-apply VT_UI4=1 low-latency after media types so CMSH264DecoderMFT
	// holds 0 frames in its High-Profile DPB reorder buffer!
	codecSetLowLatency(v.mft, v.codec)

	comCall(v.mft, vtMFTProcessMessage, mftMessageNotifyBeginStreaming, 0)
	comCall(v.mft, vtMFTProcessMessage, mftMessageNotifyStartOfStream, 0)
	return nil
}

func (v *H264View) lockD3D() func() {
	if !v.hwDec || v.devMgr == nil || v.devHandle == 0 {
		return func() {}
	}
	var lockedDev unsafe.Pointer
	if failed(comCall(v.devMgr, vtDXGIMgrLockDevice, v.devHandle, uintptr(unsafe.Pointer(&iidID3D11Device)), uintptr(unsafe.Pointer(&lockedDev)), 1)) {
		return func() {}
	}
	return func() {
		release(&lockedDev)
		comCall(v.devMgr, vtDXGIMgrUnlockDevice, v.devHandle, 0)
	}
}

func (v *H264View) selectNV12Output() error {
	for idx := uint32(0); idx < 32; idx++ {
		var mt unsafe.Pointer
		if failed(comCall(v.mft, vtMFTGetOutputAvailableType, uintptr(v.outID), uintptr(idx), uintptr(unsafe.Pointer(&mt)))) {
			break
		}
		sub, ok := attrGetGUID(mt, &mfMTSubtype)
		if ok && sub == mfVideoFormatNV12 {
			var fs uint64
			if !failed(comCall(mt, vtAttrGetUINT64, uintptr(unsafe.Pointer(&mfMTFrameSize)), uintptr(unsafe.Pointer(&fs)))) && fs != 0 {
				v.decW = int(fs >> 32)
				v.decH = int(uint32(fs))
			}
			hr := comCall(v.mft, vtMFTSetOutputType, uintptr(v.outID), uintptr(mt), 0)
			release(&mt)
			if !failed(hr) {
				var osi mftOutputStreamInfo
				comCall(v.mft, vtMFTGetOutputStreamInfo, uintptr(v.outID), uintptr(unsafe.Pointer(&osi)))
				v.provOut = osi.Flags&(mftOutputStreamProvidesSamples|mftOutputStreamCanProvideSamples) != 0
				v.outSize = max(osi.Size, uint32(v.decW*v.decH*3/2))
				if v.shdr != nil {
					v.shdr.close()
					v.shdr = nil
				}
				if v.vpDec != nil {
					v.vpDec.close()
					v.vpDec = nil
				}
				// Primary path: exact HLSL pixel shader (bypasses driver video contrast filters).
				v.shdr, _ = newShaderNV12Renderer(v.device, v.ctx, v.decW, v.decH, v.w, v.h)
				if v.shdr == nil {
					vp, err := newVideoProcessor(v.device, v.ctx, v.decW, v.decH, v.w, v.h, 60, dxgiColorSpaceYCbCrStudioG22Left709, dxgiColorSpaceRGBFullG22NoneP709)
					if err != nil {
						return err
					}
					v.vpDec = vp
				}
				return nil
			}
			continue
		}
		release(&mt)
	}
	return errors.New("decoder has no NV12 output")
}

func (v *H264View) decodeAndPresentOnThread(au []byte, skipPresent bool) (decMs, paintMs float64, err error) {
	if v.mft == nil {
		return 0, 0, errors.New("decoder not configured")
	}
	t0 := time.Now()

	var sample, mb unsafe.Pointer
	if hr, _, _ := pMFCreateSample.Call(uintptr(unsafe.Pointer(&sample))); failed(hr) {
		return 0, 0, errors.New("MFCreateSample failed")
	}
	defer release(&sample)
	if hr, _, _ := pMFCreateMemoryBuffer.Call(uintptr(len(au)), uintptr(unsafe.Pointer(&mb))); failed(hr) {
		return 0, 0, errors.New("MFCreateMemoryBuffer failed")
	}
	defer release(&mb)
	var dst *byte
	if failed(comCall(mb, vtBufLock, uintptr(unsafe.Pointer(&dst)), 0, 0)) {
		return 0, 0, errors.New("Lock failed")
	}
	copy(unsafe.Slice(dst, len(au)), au)
	comCall(mb, vtBufUnlock)
	comCall(mb, vtBufSetCurrentLength, uintptr(len(au)))
	comCall(sample, vtSampleAddBuffer, uintptr(mb))
	comCall(sample, vtSampleSetSampleTime, uintptr(v.pts))
	comCall(sample, vtSampleSetSampleDuration, 166667)
	v.pts += 166667

	hr := comCall(v.mft, vtMFTProcessInput, uintptr(v.inID), uintptr(sample), 0)
	if uint32(hr) == mfErrNotAccepting {
		v.drainDecodedFrames()
		hr = comCall(v.mft, vtMFTProcessInput, uintptr(v.inID), uintptr(sample), 0)
	}
	if failed(hr) {
		return 0, 0, fmt.Errorf("decoder ProcessInput: %#x", uint32(hr))
	}
	got := v.drainDecodedFrames()
	decMs = float64(time.Since(t0).Microseconds()) / 1000
	if !got {
		return decMs, 0, nil
	}
	v.hasFrame.Store(true)
	if skipPresent || len(v.cmdCh) > 0 {
		return decMs, 0, nil
	}
	t1 := time.Now()
	v.presentOnThread()
	paintMs = float64(time.Since(t1).Microseconds()) / 1000
	return decMs, paintMs, nil
}

func (v *H264View) drainDecodedFrames() bool {
	got := false
	for {
		var odb mftOutputDataBuffer
		odb.StreamID = v.outID
		var allocSample unsafe.Pointer
		if !v.provOut {
			var buf unsafe.Pointer
			pMFCreateSample.Call(uintptr(unsafe.Pointer(&allocSample)))
			pMFCreateMemoryBuffer.Call(uintptr(v.outSize), uintptr(unsafe.Pointer(&buf)))
			if allocSample != nil && buf != nil {
				comCall(allocSample, vtSampleAddBuffer, uintptr(buf))
				odb.Sample = allocSample
			}
			release(&buf)
		}
		var status uint32
		hr := comCall(v.mft, vtMFTProcessOutput, 0, 1, uintptr(unsafe.Pointer(&odb)), uintptr(unsafe.Pointer(&status)))
		release(&odb.Events)
		if uint32(hr) == mfErrTransformStreamChange {
			release(&allocSample)
			if v.selectNV12Output() != nil {
				return got
			}
			continue
		}
		if uint32(hr) == mfErrTransformNeedMoreInput || failed(hr) {
			release(&allocSample)
			return got
		}
		if odb.Sample != nil {
			if v.extractDecodedSample(odb.Sample) {
				got = true
			}
			if v.provOut {
				release(&odb.Sample)
			}
		}
		release(&allocSample)
	}
}

func (v *H264View) extractDecodedSample(sample unsafe.Pointer) bool {
	var mb unsafe.Pointer
	if failed(comCall(sample, 40 /*GetBufferByIndex*/, 0, uintptr(unsafe.Pointer(&mb)))) || mb == nil || v.frameTex == nil {
		return false
	}
	defer release(&mb)

	srcRect := RECT{Right: int32(v.w), Bottom: int32(v.h)}
	dstRect := RECT{Right: int32(v.w), Bottom: int32(v.h)}

	if db := qi(mb, &iidIMFDXGIBuffer); db != nil {
		var tex unsafe.Pointer
		var sub uint32
		hr := comCall(db, vtDXGIBufGetResource, uintptr(unsafe.Pointer(&iidID3D11Texture2)), uintptr(unsafe.Pointer(&tex)))
		comCall(db, vtDXGIBufGetSubresource, uintptr(unsafe.Pointer(&sub)))
		release(&db)
		if !failed(hr) && tex != nil {
			unlock := v.lockD3D()
			if v.shdr != nil {
				v.shdr.copyFromDecoder(tex, sub)
				unlock()
				release(&tex)
				return true
			}
			err := v.vpDec.blt(tex, sub, &srcRect, v.frameTex, &dstRect)
			unlock()
			release(&tex)
			if err == nil {
				return true
			}
		}
	}

	var p *byte
	var curLen uint32
	if failed(comCall(mb, vtBufLock, uintptr(unsafe.Pointer(&p)), 0, uintptr(unsafe.Pointer(&curLen)))) || p == nil {
		return false
	}
	defer comCall(mb, vtBufUnlock)

	if v.swNV12 == nil {
		nd := d3d11Texture2DDesc{
			Width: uint32(v.decW), Height: uint32(v.decH), MipLevels: 1, ArraySize: 1,
			Format: dxgiFormatNV12, SampleCount: 1, Usage: d3d11UsageDefault,
			BindFlags: d3d11BindShaderResource | d3d11BindRenderTarget,
		}
		sd := nd
		sd.Usage, sd.BindFlags, sd.CPUAccess = d3d11UsageStaging, 0, d3d11CPUAccessWrite
		comCall(v.device, vtDeviceCreateTexture2D, uintptr(unsafe.Pointer(&nd)), 0, uintptr(unsafe.Pointer(&v.swNV12)))
		comCall(v.device, vtDeviceCreateTexture2D, uintptr(unsafe.Pointer(&sd)), 0, uintptr(unsafe.Pointer(&v.swStage)))
	}
	if v.swNV12 == nil || v.swStage == nil {
		return false
	}
	var mp d3d11Mapped
	if failed(comCall(v.ctx, vtCtxMap, uintptr(v.swStage), 0, d3d11MapWrite, 0, uintptr(unsafe.Pointer(&mp)))) {
		return false
	}
	src := unsafe.Slice(p, curLen)
	stride := v.decW
	if int(curLen) >= stride*v.decH*3/2 {
		pitch := int(mp.RowPitch)
		for y := 0; y < v.decH; y++ {
			copy(unsafe.Slice((*byte)(unsafe.Add(mp.Data, y*pitch)), stride), src[y*stride:(y+1)*stride])
		}
		uvSrc := src[stride*v.decH:]
		uvDst := unsafe.Add(mp.Data, v.decH*pitch)
		for y := 0; y < v.decH/2; y++ {
			copy(unsafe.Slice((*byte)(unsafe.Add(uvDst, y*pitch)), stride), uvSrc[y*stride:(y+1)*stride])
		}
	}
	comCall(v.ctx, vtCtxUnmap, uintptr(v.swStage), 0)
	if v.shdr != nil {
		comCall(v.ctx, vtCtxCopyResource, uintptr(v.shdr.nvTex), uintptr(v.swStage))
		return true
	}
	comCall(v.ctx, vtCtxCopyResource, uintptr(v.swNV12), uintptr(v.swStage))
	return v.vpDec != nil && v.vpDec.blt(v.swNV12, 0, &srcRect, v.frameTex, &dstRect) == nil
}

func (v *H264View) presentOnThread() {
	if v.closing.Load() || !v.visible.Load() || v.swap == nil || v.frameTex == nil || !v.hasFrame.Load() {
		return
	}
	cw, ch := int(v.targetW.Load()), int(v.targetH.Load())
	if cw <= 0 || ch <= 0 || v.w <= 0 || v.h <= 0 {
		return
	}
	if cw != v.swapW || ch != v.swapH {
		if v.vpScale != nil {
			v.vpScale.close()
			v.vpScale = nil
		}
		release(&v.rtv)
		release(&v.backTex)
		bufCnt := uintptr(max(2, v.swapBufCount))
		if failed(comCall(v.swap, vtSwapChainResizeBuffers, bufCnt, uintptr(cw), uintptr(ch), dxgiFormatBGRA, uintptr(v.swapFlags))) {
			return
		}
		v.swapW, v.swapH = cw, ch
		if v.createBackBufferView() != nil {
			return
		}
	}

	var dw, dh int
	if cw*v.h > ch*v.w {
		dh = ch
		dw = v.w * ch / v.h
	} else {
		dw = cw
		dh = v.h * cw / v.w
	}
	dx, dy := (cw-dw)/2, (ch-dh)/2
	if dw <= 0 || dh <= 0 {
		return
	}

	unlock := v.lockD3D()
	var black [4]float32
	comCall(v.ctx, vtCtxClearRenderTargetView, uintptr(v.rtv), uintptr(unsafe.Pointer(&black[0])))
	runtime.KeepAlive(black)

	if v.shdr != nil {
		v.shdr.draw(v.rtv, dx, dy, dw, dh)
	} else if dw == v.w && dh == v.h && dx == 0 && dy == 0 {
		comCall(v.ctx, vtCtxCopyResource, uintptr(v.backTex), uintptr(v.frameTex))
	} else {
		if v.vpScale == nil || v.vpScale.inW != v.w || v.vpScale.inH != v.h || v.vpScale.outW != cw || v.vpScale.outH != ch {
			if v.vpScale != nil {
				v.vpScale.close()
			}
			v.vpScale, _ = newVideoProcessor(v.device, v.ctx, v.w, v.h, cw, ch, 60, dxgiColorSpaceRGBFullG22NoneP709, dxgiColorSpaceRGBFullG22NoneP709)
		}
		if v.vpScale != nil {
			src := RECT{Right: int32(v.w), Bottom: int32(v.h)}
			dst := RECT{Left: int32(dx), Top: int32(dy), Right: int32(dx + dw), Bottom: int32(dy + dh)}
			v.vpScale.blt(v.frameTex, 0, &src, v.backTex, &dst)
		}
	}
	unlock()
	comCall(v.swap, vtSwapChainPresent, 0, uintptr(v.presentFlags))
}

func (v *H264View) closeDecoderOnThread() {
	v.hasFrame.Store(false)
	if v.mft != nil {
		comCall(v.mft, vtMFTProcessMessage, mftMessageNotifyEndStreaming, 0)
		comCall(v.mft, vtMFTProcessMessage, mftMessageCommandFlush, 0)
	}
	if v.shdr != nil {
		v.shdr.close()
		v.shdr = nil
	}
	if v.vpDec != nil {
		v.vpDec.close()
		v.vpDec = nil
	}
	release(&v.swStage)
	release(&v.swNV12)
	release(&v.frameTex)
	release(&v.codec)
	release(&v.mft)
	if v.devMgr != nil && v.devHandle != 0 {
		comCall(v.devMgr, vtDXGIMgrCloseDeviceHandle, v.devHandle)
		v.devHandle = 0
	}
	release(&v.devMgr)
}

// Close signals the dedicated GPU thread to release all COM resources without
// blocking the UI message thread (preventing DXGI teardown deadlocks).
func (v *H264View) Close() {
	v.closing.Store(true)
	v.childHwnd.Store(0)
}
