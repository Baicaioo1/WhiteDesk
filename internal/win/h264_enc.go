//go:build windows && amd64

package win

import (
	"errors"
	"fmt"
	"log"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"landesk/internal/platform"
	"landesk/internal/proto"
)

// OpenH264 implements platform.H264Provider on Screen.
func (Screen) OpenH264(m proto.Monitor, fps, bitrate int) (platform.H264Capturer, error) {
	c, err := openH264Capturer(m, fps, bitrate)
	if err != nil {
		logOnce("GPU H.264 不可用，回退分块模式: " + err.Error())
		return nil, err
	}
	return c, nil
}

type h264Capturer struct {
	mon         proto.Monitor
	w, h        int
	fps         int
	monHz       int
	encFPS      int
	bitrate     int
	method      string
	adapterLUID uint64

	device   unsafe.Pointer
	ctx      unsafe.Pointer
	dupl     unsafe.Pointer
	shdr     *shaderRGBToNV12
	vp       *videoProcessor
	deskTex  unsafe.Pointer    // cached latest desktop GPU texture
	nv12Tex  [8]unsafe.Pointer // 8-slot ring prevents async MFT surface overwrite hazards
	texIdx   int
	stageTex unsafe.Pointer // CPU readable NV12 fallback if MFT rejects D3D manager

	act       unsafe.Pointer // owning IMFActivate (must call ShutdownObject after MFT release)
	devMgr    unsafe.Pointer
	devHandle uintptr
	mft       unsafe.Pointer
	codec     unsafe.Pointer
	evGen     unsafe.Pointer
	inID      uint32
	outID     uint32
	isAsync   bool
	hwD3D     bool
	streaming bool
	provOut   bool
	outSize   uint32

	needInput  int
	haveDesk   bool
	settleLeft int // extra frames encoded after motion stops to sharpen quality
	dirtyRun   int
	pts        int64
	lastCapAt  time.Time
	lastEncAt  time.Time
	lastKeyAt  time.Time
}

func openH264Capturer(m proto.Monitor, fps, bitrate int) (c *h264Capturer, err error) {
	if err := initMF(); err != nil {
		return nil, err
	}
	w, h := m.W&^1, m.H&^1
	if w < 64 || h < 64 {
		return nil, errors.New("monitor too small")
	}
	if fps <= 0 {
		fps = 60
	}
	if bitrate <= 0 {
		bitrate = 20_000_000
	}
	adapter, output, err := findDXGIOutput(m)
	if err != nil {
		return nil, err
	}
	defer release(&adapter)
	defer release(&output)

	c = &h264Capturer{
		mon:         m,
		w:           w,
		h:           h,
		fps:         fps,
		bitrate:     bitrate,
		adapterLUID: adapterLUID(adapter),
	}
	defer func() {
		if err != nil {
			c.Close()
		}
	}()

	// Create D3D11 device on the monitor's GPU with video + BGRA support.
	flags := uintptr(0x20 | 0x800) // BGRA_SUPPORT | VIDEO_SUPPORT
	hr, _, _ := pD3D11CreateDevice.Call(uintptr(adapter), 0, 0, flags, 0, 0, 7,
		uintptr(unsafe.Pointer(&c.device)), 0, uintptr(unsafe.Pointer(&c.ctx)))
	if failed(hr) {
		hr, _, _ = pD3D11CreateDevice.Call(uintptr(adapter), 0, 0, 0x20, 0, 0, 7,
			uintptr(unsafe.Pointer(&c.device)), 0, uintptr(unsafe.Pointer(&c.ctx)))
		if failed(hr) {
			return nil, fmt.Errorf("D3D11CreateDevice: %#x", uint32(hr))
		}
	}
	enableMultithread(c.device)
	tuneLowLatencyDXGIDevice(c.device)

	var dd dxgiOutduplDesc
	c.dupl, dd, err = openDuplicationH264(c.device, output)
	if err != nil {
		return nil, err
	}
	if int(dd.Width) != m.W || int(dd.Height) != m.H || (dd.Rotation != 0 && dd.Rotation != 1) || dd.DesktopInSysMem != 0 {
		return nil, fmt.Errorf("duplication %dx%d rot=%d sysmem=%d", dd.Width, dd.Height, dd.Rotation, dd.DesktopInSysMem)
	}
	c.monHz = 60
	if dd.RefreshDen > 0 && dd.RefreshNum > 0 {
		hz := int((dd.RefreshNum + dd.RefreshDen/2) / dd.RefreshDen)
		if hz >= 24 && hz <= 360 {
			c.monHz = hz
		}
	}
	c.encFPS = min(c.fps, max(30, c.monHz))

	// Cached desktop texture (keeps the desktop format, including HDR/10-bit).
	deskDesc := d3d11Texture2DDesc{
		Width: uint32(m.W), Height: uint32(m.H), MipLevels: 1, ArraySize: 1,
		Format: dd.Format, SampleCount: 1, Usage: d3d11UsageDefault,
		BindFlags: d3d11BindRenderTarget | d3d11BindShaderResource,
	}
	if failed(comCall(c.device, vtDeviceCreateTexture2D, uintptr(unsafe.Pointer(&deskDesc)), 0, uintptr(unsafe.Pointer(&c.deskTex)))) {
		deskDesc.BindFlags = 0
		if failed(comCall(c.device, vtDeviceCreateTexture2D, uintptr(unsafe.Pointer(&deskDesc)), 0, uintptr(unsafe.Pointer(&c.deskTex)))) {
			return nil, errors.New("create deskTex failed")
		}
	}
	runtime.KeepAlive(deskDesc)

	// 8-slot NV12 texture ring for GPU color conversion + async hardware encoder input.
	nvDesc := d3d11Texture2DDesc{
		Width: uint32(w), Height: uint32(h), MipLevels: 1, ArraySize: 1,
		Format: dxgiFormatNV12, SampleCount: 1, Usage: d3d11UsageDefault,
		BindFlags: d3d11BindRenderTarget | d3d11BindVideoEncoder | d3d11BindShaderResource,
	}
	for i := range c.nv12Tex {
		if failed(comCall(c.device, vtDeviceCreateTexture2D, uintptr(unsafe.Pointer(&nvDesc)), 0, uintptr(unsafe.Pointer(&c.nv12Tex[i])))) {
			nvDesc.BindFlags = d3d11BindRenderTarget
			if failed(comCall(c.device, vtDeviceCreateTexture2D, uintptr(unsafe.Pointer(&nvDesc)), 0, uintptr(unsafe.Pointer(&c.nv12Tex[i])))) {
				return nil, errors.New("create NV12 texture failed")
			}
		}
	}
	runtime.KeepAlive(nvDesc)

	// Prefer exact HLSL pixel-shader conversion (zero GPU driver video-filter
	// contrast stretching and exact HDR SDR-white normalization), with VideoProcessor fallback.
	c.shdr, _ = newShaderRGBToNV12(c.device, c.ctx, c.deskTex, c.nv12Tex[:], dd.Format, m.Name, w, h)
	c.vp, err = newVideoProcessor(c.device, c.ctx, m.W, m.H, w, h, c.encFPS, dxgiColorSpaceRGBFullG22NoneP709, dxgiColorSpaceYCbCrStudioG22Left709)
	if err != nil && c.shdr == nil {
		return nil, err
	}

	if err := c.initEncoder(true); err != nil {
		if err2 := c.initEncoder(false); err2 != nil {
			return nil, fmt.Errorf("%v; sw fallback: %v", err, err2)
		}
	}

	// Grab initial desktop image; if the desktop is completely static (e.g.
	// right after UAC / Task Manager opened with no repaints), seed deskTex
	// via a one-shot GDI BitBlt so H.264 starts immediately instead of failing!
	for i := 0; i < 3 && !c.haveDesk; i++ {
		if _, err := c.grabDesktop(30); err != nil {
			return nil, err
		}
	}
	if !c.haveDesk && dd.Format == dxgiFormatBGRA {
		if gdi, gerr := openGDI(m); gerr == nil {
			if f, ferr := gdi.Capture(); ferr == nil && len(f.Pix) >= m.W*m.H*4 {
				unlock := c.lockD3D()
				comCall(c.ctx, vtCtxUpdateSubresource, uintptr(c.deskTex), 0, 0, uintptr(unsafe.Pointer(&f.Pix[0])), uintptr(m.W*4), 0)
				runtime.KeepAlive(f.Pix)
				unlock()
				c.haveDesk = true
			}
			gdi.Close()
		}
	}
	if !c.haveDesk {
		return nil, errors.New("no initial desktop frame")
	}
	return c, nil
}

// lockD3D serializes immediate-context GPU operations with the hardware MFT's
// internal worker threads via IMFDXGIDeviceManager::LockDevice, preventing
// concurrent D3D11 context state corruption crashes in GPU drivers.
func (c *h264Capturer) lockD3D() func() {
	if !c.hwD3D || c.devMgr == nil || c.devHandle == 0 {
		return func() {}
	}
	var lockedDev unsafe.Pointer
	if failed(comCall(c.devMgr, vtDXGIMgrLockDevice, c.devHandle, uintptr(unsafe.Pointer(&iidID3D11Device)), uintptr(unsafe.Pointer(&lockedDev)), 1)) {
		return func() {}
	}
	return func() {
		release(&lockedDev)
		comCall(c.devMgr, vtDXGIMgrUnlockDevice, c.devHandle, 0)
	}
}

func (c *h264Capturer) initEncoder(preferHW bool) error {
	c.closeEncoder()
	// IMPORTANT: Pass NULL (0) for pInputType! Many NVIDIA NVENC and AMD AMF
	// hardware MFTs do not register input subtypes in the registry and only
	// expose NV12 dynamically after SetOutputType(H264) is called.
	outInfo := mftRegisterTypeInfo{MajorType: mfMediaTypeVideo, SubType: mfVideoFormatH264}
	flags := uint32(mftEnumFlagSyncMFT | mftEnumFlagAsyncMFT | mftEnumFlagSortAndFilter)
	if preferHW {
		flags |= mftEnumFlagHardware
	}
	var actsPtr **unsafe.Pointer
	var count uint32
	hr, _, _ := pMFTEnumEx.Call(
		uintptr(unsafe.Pointer(&mftCategoryVideoEncoder)),
		uintptr(flags),
		0,
		uintptr(unsafe.Pointer(&outInfo)),
		uintptr(unsafe.Pointer(&actsPtr)),
		uintptr(unsafe.Pointer(&count)),
	)
	runtime.KeepAlive(outInfo)
	if failed(hr) || count == 0 || actsPtr == nil {
		return errors.New("no H.264 encoder MFT found")
	}
	acts := unsafe.Slice((*unsafe.Pointer)(unsafe.Pointer(actsPtr)), count)
	defer func() {
		for i := range acts {
			release(&acts[i])
		}
		pCoTaskMemFree.Call(uintptr(unsafe.Pointer(actsPtr)))
	}()

	var lastErr error
	for i := range acts {
		act := acts[i]
		// On dual-GPU machines, skip hardware MFTs bound to a different GPU adapter
		// so we never feed our D3D11Device into another vendor's driver MFT.
		if preferHW && c.adapterLUID != 0 {
			if luid, ok := attrGetUINT64(act, &mftEnumAdapterLUID); ok && luid != 0 && luid != c.adapterLUID {
				continue
			}
		}
		name := attrGetString(act, &mftFriendlyNameAttribute)
		var mft unsafe.Pointer
		if failed(comCall(act, vtActivateObject, uintptr(unsafe.Pointer(&iidIMFTransform)), uintptr(unsafe.Pointer(&mft)))) || mft == nil {
			continue
		}
		if err := c.configureMFT(mft, preferHW, name); err != nil {
			lastErr = err
			// Cleanly release all partial references (evGen, codec, mft, devMgr)
			// and zero c.mft BEFORE calling ShutdownObject so Close() never double-frees!
			c.closeEncoder()
			comCall(act, vtShutdownObject)
			continue
		}
		// Keep owning IMFActivate alive until closeEncoder() shuts it down.
		c.act = act
		acts[i] = nil
		log.Printf("H.264 encoder active: %s (%s) %dx%d @ %dfps (mon=%dHz) hwD3D=%v async=%v", c.method, name, c.w, c.h, c.encFPS, c.monHz, c.hwD3D, c.isAsync)
		return nil
	}
	if lastErr != nil {
		return lastErr
	}
	return errors.New("all H.264 encoders failed to initialize")
}

func (c *h264Capturer) configureMFT(mft unsafe.Pointer, useD3D bool, name string) error {
	c.mft = mft
	c.isAsync = false
	c.hwD3D = false
	c.streaming = false
	c.needInput = 0

	var attrs unsafe.Pointer
	if !failed(comCall(mft, vtMFTGetAttributes, uintptr(unsafe.Pointer(&attrs)))) && attrs != nil {
		if v, ok := attrGetUINT32(attrs, &mfTransformAsync); ok && v != 0 {
			attrSetUINT32(attrs, &mfTransformAsyncUnlock, 1)
			c.isAsync = true
		}
		attrSetUINT32(attrs, &mfLowLatency, 1)
		release(&attrs)
	}
	if c.isAsync {
		c.evGen = qi(mft, &iidIMFMediaEventGenerator)
		if c.evGen == nil {
			return errors.New("async MFT missing IMFMediaEventGenerator")
		}
	}

	// Bind D3D11 device manager for zero-copy GPU texture encoding, and open
	// our own device handle for LockDevice/UnlockDevice thread synchronization.
	if useD3D && pMFCreateDXGIDeviceManager.Find() == nil {
		var token uint32
		var mgr unsafe.Pointer
		if hr, _, _ := pMFCreateDXGIDeviceManager.Call(uintptr(unsafe.Pointer(&token)), uintptr(unsafe.Pointer(&mgr))); !failed(hr) && mgr != nil {
			if !failed(comCall(mgr, vtDXGIMgrResetDevice, uintptr(c.device), uintptr(token))) {
				if !failed(comCall(mft, vtMFTProcessMessage, mftMessageSetD3DManager, uintptr(mgr))) {
					c.devMgr = mgr
					c.hwD3D = true
					var dh uintptr
					if !failed(comCall(mgr, vtDXGIMgrOpenDeviceHandle, uintptr(unsafe.Pointer(&dh)))) {
						c.devHandle = dh
					}
				}
			}
			if !c.hwD3D {
				release(&mgr)
			}
		}
	}

	// Stream IDs (usually 0, 0, but hardware MFTs may assign custom IDs).
	if failed(comCall(mft, vtMFTGetStreamIDs, 1, uintptr(unsafe.Pointer(&c.inID)), 1, uintptr(unsafe.Pointer(&c.outID)))) {
		c.inID, c.outID = 0, 0
	}

	// Low-latency, zero B-frames, MaxQP ceiling & motion estimation before setting types.
	c.codec = qi(mft, &iidICodecAPI)
	c.applyRateControl()

	// 1. Set Output Type (H.264) with Level 5.2 + resolution/FPS fallback tiers so
	// 1080p120, 2K120, and 4K60/120 monitors NEVER fail SetOutputType and drop to CPU tiles!
	type outTier struct {
		profile uint32
		level   uint32
		fps     int
		bitrate int
	}
	fps60 := min(c.encFPS, 60)
	tiers := []outTier{
		{100, 52, c.encFPS, c.bitrate},
		{100, 0, c.encFPS, min(c.bitrate, 45_000_000)},
		{100, 52, fps60, min(c.bitrate, 45_000_000)},
		{100, 51, fps60, min(c.bitrate, 40_000_000)},
		{100, 0, fps60, min(c.bitrate, 35_000_000)},
		{66, 0, fps60, min(c.bitrate, 25_000_000)},
		{66, 0, 30, min(c.bitrate, 16_000_000)},
	}
	outSet := false
	var lastOutHR uintptr
	for _, tr := range tiers {
		var outMT unsafe.Pointer
		if hr, _, _ := pMFCreateMediaType.Call(uintptr(unsafe.Pointer(&outMT))); failed(hr) || outMT == nil {
			continue
		}
		attrSetGUID(outMT, &mfMTMajorType, &mfMediaTypeVideo)
		attrSetGUID(outMT, &mfMTSubtype, &mfVideoFormatH264)
		attrSetUINT32(outMT, &mfMTAvgBitrate, uint32(tr.bitrate))
		attrSetUINT32(outMT, &mfMTInterlaceMode, 2) // Progressive
		attrSetUINT64(outMT, &mfMTFrameSize, pack2U32(uint32(c.w), uint32(c.h)))
		attrSetUINT64(outMT, &mfMTFrameRate, pack2U32(uint32(max(1, tr.fps)), 1))
		attrSetUINT64(outMT, &mfMTPixelAspectRatio, pack2U32(1, 1))
		attrSetUINT32(outMT, &mfMTMPEG2Profile, tr.profile)
		if tr.level != 0 {
			attrSetUINT32(outMT, &mfMTMPEG2Level, tr.level)
		}
		hr := comCall(mft, vtMFTSetOutputType, uintptr(c.outID), uintptr(outMT), 0)
		release(&outMT)
		if !failed(hr) {
			c.encFPS = max(1, tr.fps)
			c.bitrate = tr.bitrate
			outSet = true
			break
		}
		lastOutHR = hr
	}
	if !outSet {
		return fmt.Errorf("SetOutputType(%s): %#x", name, uint32(lastOutHR))
	}

	// 2. Set Input Type (NV12) — prefer MFT's advertised type if available.
	inSet := false
	for idx := uint32(0); idx < 32; idx++ {
		var cand unsafe.Pointer
		if failed(comCall(mft, vtMFTGetInputAvailableType, uintptr(c.inID), uintptr(idx), uintptr(unsafe.Pointer(&cand)))) {
			break
		}
		sub, ok := attrGetGUID(cand, &mfMTSubtype)
		if ok && sub == mfVideoFormatNV12 {
			attrSetUINT64(cand, &mfMTFrameSize, pack2U32(uint32(c.w), uint32(c.h)))
			attrSetUINT64(cand, &mfMTFrameRate, pack2U32(uint32(c.encFPS), 1))
			attrSetUINT32(cand, &mfMTInterlaceMode, 2)
			attrSetUINT64(cand, &mfMTPixelAspectRatio, pack2U32(1, 1))
			if !failed(comCall(mft, vtMFTSetInputType, uintptr(c.inID), uintptr(cand), 0)) {
				inSet = true
			}
		}
		release(&cand)
		if inSet {
			break
		}
	}
	if !inSet {
		var inMT unsafe.Pointer
		pMFCreateMediaType.Call(uintptr(unsafe.Pointer(&inMT)))
		defer release(&inMT)
		attrSetGUID(inMT, &mfMTMajorType, &mfMediaTypeVideo)
		attrSetGUID(inMT, &mfMTSubtype, &mfVideoFormatNV12)
		attrSetUINT32(inMT, &mfMTInterlaceMode, 2)
		attrSetUINT64(inMT, &mfMTFrameSize, pack2U32(uint32(c.w), uint32(c.h)))
		attrSetUINT64(inMT, &mfMTFrameRate, pack2U32(uint32(c.encFPS), 1))
		attrSetUINT64(inMT, &mfMTPixelAspectRatio, pack2U32(1, 1))
		if hr := comCall(mft, vtMFTSetInputType, uintptr(c.inID), uintptr(inMT), 0); failed(hr) {
			return fmt.Errorf("SetInputType(%s): %#x", name, uint32(hr))
		}
	}

	// Re-apply low-latency & quality rate control after media types are set.
	c.applyRateControl()

	var osi mftOutputStreamInfo
	comCall(mft, vtMFTGetOutputStreamInfo, uintptr(c.outID), uintptr(unsafe.Pointer(&osi)))
	c.provOut = osi.Flags&(mftOutputStreamProvidesSamples|mftOutputStreamCanProvideSamples) != 0
	c.outSize = max(osi.Size, uint32(c.w*c.h))

	if !c.hwD3D {
		unlock := c.lockD3D()
		err := c.ensureStaging()
		unlock()
		if err != nil {
			return err
		}
	}

	comCall(mft, vtMFTProcessMessage, mftMessageNotifyBeginStreaming, 0)
	comCall(mft, vtMFTProcessMessage, mftMessageNotifyStartOfStream, 0)
	c.streaming = true

	tag := "H264"
	upper := strings.ToUpper(name)
	switch {
	case strings.Contains(upper, "NVIDIA") || strings.Contains(upper, "NVENC"):
		tag = "NVENC"
	case strings.Contains(upper, "AMD") || strings.Contains(upper, "AMF") || strings.Contains(upper, "AVC"):
		if c.hwD3D {
			tag = "AMF"
		}
	case strings.Contains(upper, "INTEL") || strings.Contains(upper, "QUICK"):
		tag = "QSV"
	case c.hwD3D:
		tag = "GPU-H264"
	}
	c.method = tag
	return nil
}

func (c *h264Capturer) ensureStaging() error {
	if c.stageTex != nil {
		return nil
	}
	td := d3d11Texture2DDesc{
		Width: uint32(c.w), Height: uint32(c.h), MipLevels: 1, ArraySize: 1,
		Format: dxgiFormatNV12, SampleCount: 1, Usage: d3d11UsageStaging, CPUAccess: d3d11CPUAccessRead,
	}
	if failed(comCall(c.device, vtDeviceCreateTexture2D, uintptr(unsafe.Pointer(&td)), 0, uintptr(unsafe.Pointer(&c.stageTex)))) {
		return errors.New("create NV12 staging texture failed")
	}
	return nil
}

func (c *h264Capturer) Method() string   { return c.method }
func (c *h264Capturer) Size() (w, h int) { return c.w, c.h }

func (c *h264Capturer) applyRateControl() {
	codecSetLowLatency(c.mft, c.codec)
	codecSetUI4(c.codec, &codecAPIAVEncMPVDefaultBPicCount, 0)
	// QualityVsSpeed=70 enables accurate quarter-pel motion estimation on NVENC/QSV/AMF
	// (<1 ms on modern GPUs) so dragged windows move cleanly without smeared residuals.
	codecSetUI4(c.codec, &codecAPIAVEncCommonQualityVsSpeed, 70)
	codecSetUI4(c.codec, &codecAPIAVEncMPVGOPSize, uint32(max(20, c.encFPS/2)))

	// UnconstrainedVBR (2) with CBR (0) fallback + resolution-independent MaxQP
	// so Smooth / Balanced / Auto / Sharp produce clearly distinct fidelity.
	if !codecSetUI4(c.codec, &codecAPIAVEncCommonRateControl, 2) {
		codecSetUI4(c.codec, &codecAPIAVEncCommonRateControl, 0)
	}
	bpp := float64(c.bitrate) / float64(max(1, c.w*c.h))
	var maxQP uint32
	var maxBR int
	switch {
	case bpp >= 24:
		maxQP = 16
		maxBR = min(c.bitrate*2, 180_000_000)
	case bpp >= 14:
		maxQP = 22
		maxBR = min(c.bitrate*2, 120_000_000)
	case bpp >= 7:
		maxQP = 26
		maxBR = min(c.bitrate*16/10, 70_000_000)
	default:
		maxQP = 32
		maxBR = min(c.bitrate*14/10, 30_000_000)
	}
	codecSetUI4(c.codec, &codecAPIAVEncCommonMeanBitRate, uint32(c.bitrate))
	codecSetUI4(c.codec, &codecAPIAVEncCommonMaxBitRate, uint32(maxBR))
	codecSetUI4(c.codec, &codecAPIAVEncVideoMaxQP, maxQP)
}

func (c *h264Capturer) SetRate(fps, bitrate int) {
	changed := false
	if fps > 0 && fps != c.fps {
		c.fps = fps
		c.encFPS = min(c.fps, max(30, c.monHz))
		changed = true
	}
	if bitrate > 0 && bitrate != c.bitrate {
		c.bitrate = bitrate
		changed = true
	}
	if changed {
		c.applyRateControl()
	}
}

// grabDesktop waits up to waitMs for a new desktop frame on VSync and copies
// it into c.deskTex on the GPU. If AcquireNextFrame wakes early on a mouse-only
// cursor move (LastPresentTime == 0), it keeps waiting briefly so 200Hz mouse
// drags never skip upcoming desktop VSync frames.
func (c *h264Capturer) grabDesktop(waitMs int) (bool, error) {
	deadline := time.Now().Add(time.Duration(max(0, waitMs)) * time.Millisecond)
	mouseWaitCap := time.Now().Add(time.Duration(min(max(0, waitMs), 8)) * time.Millisecond)

	for {
		remMs := 0
		if waitMs > 0 {
			remMs = int(time.Until(deadline).Milliseconds())
			if remMs < 0 {
				remMs = 0
			}
		}
		var info dxgiFrameInfo
		var res unsafe.Pointer
		hr := comCall(c.dupl, vtDuplAcquireNextFrame, uintptr(uint32(remMs)), uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&res)))
		if uint32(hr) == dxgiErrWaitTimeout {
			return false, nil
		}
		if failed(hr) {
			return false, fmt.Errorf("AcquireNextFrame: %#x", uint32(hr))
		}
		updated := info.LastPresentTime != 0 || info.AccumulatedFrames > 0 || !c.haveDesk
		if updated {
			if tex := qi(res, &iidID3D11Texture2); tex != nil {
				unlock := c.lockD3D()
				comCall(c.ctx, vtCtxCopyResource, uintptr(c.deskTex), uintptr(tex))
				unlock()
				release(&tex)
				c.haveDesk = true
			}
		}
		release(&res)
		comCall(c.dupl, vtDuplReleaseFrame)
		runtime.KeepAlive(info)
		if updated || waitMs <= 0 || time.Now().After(mouseWaitCap) {
			return updated, nil
		}
	}
}

func (c *h264Capturer) NextPacket(waitMs int, forceIDR bool) ([]byte, bool, float64, float64, error) {
	// Enforce the requested FPS cap consistently regardless of detected monitor Hz.
	// Anchor pacing to lastCapAt (before encode) so encode latency doesn't skip VSync edges.
	if !forceIDR && c.fps > 0 && !c.lastCapAt.IsZero() {
		iv := time.Second/time.Duration(c.fps) - 1500*time.Microsecond
		if rem := iv - time.Since(c.lastCapAt); rem > 0 {
			time.Sleep(rem)
		}
	}

	t0 := time.Now()
	updated, err := c.grabDesktop(waitMs)
	if err != nil {
		return nil, false, 0, 0, err
	}
	if updated {
		c.lastCapAt = time.Now()
		c.dirtyRun++
		c.settleLeft = 4
	} else if !forceIDR && c.settleLeft <= 0 {
		return nil, false, 0, 0, nil
	} else if !updated && c.settleLeft > 0 {
		c.lastCapAt = time.Now()
		c.settleLeft--
		// Emit a clean intra refresh frame right as motion finishes settling so
		// P_Skip macroblocks never leave quantization trails frozen on screen!
		if c.settleLeft == 0 && c.dirtyRun > 0 && time.Since(c.lastKeyAt) >= 200*time.Millisecond {
			forceIDR = true
		}
	}
	capMs := float64(time.Since(t0).Microseconds()) / 1000

	t1 := time.Now()
	slot := c.texIdx
	nv := c.nv12Tex[slot]
	c.texIdx = (c.texIdx + 1) % len(c.nv12Tex)

	unlock := c.lockD3D()
	converted := false
	if c.shdr != nil {
		if err := c.shdr.convertSlot(slot); err == nil {
			converted = true
		} else {
			c.shdr.close()
			c.shdr = nil
		}
	}
	if !converted {
		if c.vp == nil {
			unlock()
			return nil, false, capMs, 0, errors.New("no color converter")
		}
		srcRect := RECT{Right: int32(c.w), Bottom: int32(c.h)}
		dstRect := RECT{Right: int32(c.w), Bottom: int32(c.h)}
		if err := c.vp.blt(c.deskTex, 0, &srcRect, nv, &dstRect); err != nil {
			unlock()
			return nil, false, capMs, 0, err
		}
	}
	sample, err := c.makeInputSampleLocked(nv)
	unlock()
	if err != nil {
		return nil, false, capMs, 0, err
	}

	if forceIDR {
		codecSetUI4(c.codec, &codecAPIAVEncVideoForceKeyFrame, 1)
	}

	baseDur := int64(10_000_000 / max(1, c.encFPS))
	dur := baseDur
	if !c.lastEncAt.IsZero() {
		if elapsed := time.Since(c.lastEncAt).Nanoseconds() / 100; elapsed > baseDur {
			dur = min(elapsed, baseDur*3)
		}
	}
	c.lastEncAt = time.Now()
	comCall(sample, vtSampleSetSampleTime, uintptr(c.pts))
	comCall(sample, vtSampleSetSampleDuration, uintptr(dur))
	c.pts += dur

	au, key, err := c.encodeSample(sample)
	release(&sample)
	if err != nil && c.hwD3D {
		// Driver accepted D3D manager initially but rejected GPU surface at
		// runtime: switch to NV12 staging buffer transparently.
		c.hwD3D = false
		unlock2 := c.lockD3D()
		s2, e2 := c.makeInputSampleLocked(nv)
		unlock2()
		if e2 == nil {
			comCall(s2, vtSampleSetSampleTime, uintptr(c.pts))
			comCall(s2, vtSampleSetSampleDuration, uintptr(dur))
			au, key, err = c.encodeSample(s2)
			release(&s2)
		}
	}
	if key || forceIDR {
		c.lastKeyAt = time.Now()
		c.dirtyRun = 0
	}
	encMs := float64(time.Since(t1).Microseconds()) / 1000
	return au, key, capMs, encMs, err
}

// makeInputSampleLocked creates an IMFSample from nvTex; caller must hold lockD3D().
func (c *h264Capturer) makeInputSampleLocked(nvTex unsafe.Pointer) (unsafe.Pointer, error) {
	var sample, buf unsafe.Pointer
	if hr, _, _ := pMFCreateSample.Call(uintptr(unsafe.Pointer(&sample))); failed(hr) {
		return nil, errors.New("MFCreateSample failed")
	}
	if c.hwD3D && pMFCreateDXGISurfaceBuffer.Find() == nil {
		comCall(c.ctx, vtCtxFlush)
		hr, _, _ := pMFCreateDXGISurfaceBuffer.Call(uintptr(unsafe.Pointer(&iidID3D11Texture2)), uintptr(nvTex), 0, 0, uintptr(unsafe.Pointer(&buf)))
		if !failed(hr) && buf != nil {
			comCall(sample, vtSampleAddBuffer, uintptr(buf))
			release(&buf)
			return sample, nil
		}
	}
	if err := c.ensureStaging(); err != nil {
		release(&sample)
		return nil, err
	}
	comCall(c.ctx, vtCtxCopyResource, uintptr(c.stageTex), uintptr(nvTex))
	var mp d3d11Mapped
	if failed(comCall(c.ctx, vtCtxMap, uintptr(c.stageTex), 0, d3d11MapRead, 0, uintptr(unsafe.Pointer(&mp)))) {
		release(&sample)
		return nil, errors.New("map NV12 failed")
	}
	defer comCall(c.ctx, vtCtxUnmap, uintptr(c.stageTex), 0)

	nvSize := c.w * c.h * 3 / 2
	if hr, _, _ := pMFCreateMemoryBuffer.Call(uintptr(nvSize), uintptr(unsafe.Pointer(&buf))); failed(hr) {
		release(&sample)
		return nil, errors.New("MFCreateMemoryBuffer failed")
	}
	var dstPtr *byte
	if failed(comCall(buf, vtBufLock, uintptr(unsafe.Pointer(&dstPtr)), 0, 0)) {
		release(&buf)
		release(&sample)
		return nil, errors.New("lock buffer failed")
	}
	dst := unsafe.Slice(dstPtr, nvSize)
	pitch := int(mp.RowPitch)
	// Y plane (h rows of w bytes)
	for y := 0; y < c.h; y++ {
		copy(dst[y*c.w:(y+1)*c.w], unsafe.Slice((*byte)(unsafe.Add(mp.Data, y*pitch)), c.w))
	}
	// UV plane (h/2 rows of w bytes immediately after h*pitch in D3D11 NV12)
	uvOff := c.w * c.h
	uvSrc := unsafe.Add(mp.Data, c.h*pitch)
	for y := 0; y < c.h/2; y++ {
		copy(dst[uvOff+y*c.w:uvOff+(y+1)*c.w], unsafe.Slice((*byte)(unsafe.Add(uvSrc, y*pitch)), c.w))
	}
	comCall(buf, vtBufUnlock)
	comCall(buf, vtBufSetCurrentLength, uintptr(nvSize))
	comCall(sample, vtSampleAddBuffer, uintptr(buf))
	release(&buf)
	return sample, nil
}

func (c *h264Capturer) encodeSample(sample unsafe.Pointer) ([]byte, bool, error) {
	var out []byte
	var key bool

	if c.isAsync {
		// Wait up to 200 ms for an input slot while draining queued output
		// events; never block indefinitely on GetEvent(0).
		inDeadline := time.Now().Add(200 * time.Millisecond)
		for c.needInput == 0 {
			ev, ok, err := c.pollEvent()
			if err != nil {
				return nil, false, err
			}
			if !ok {
				if time.Now().After(inDeadline) {
					return nil, false, errors.New("encoder input timeout")
				}
				time.Sleep(500 * time.Microsecond)
				continue
			}
			switch ev {
			case meTransformNeedInput:
				c.needInput++
			case meTransformHaveOutput:
				if b, k, _ := c.pullOutput(); len(b) > 0 {
					out = append(out, b...)
					key = key || k
				}
			}
		}
		c.needInput--
		if hr := comCall(c.mft, vtMFTProcessInput, uintptr(c.inID), uintptr(sample), 0); failed(hr) {
			return nil, false, fmt.Errorf("ProcessInput: %#x", uint32(hr))
		}
		// Fast-spin briefly before sleeping so sub-millisecond hardware encodes
		// (0.4-1.5 ms on NVENC/QSV/AMF) return immediately on the same tick!
		encStart := time.Now()
		deadline := encStart.Add(25 * time.Millisecond)
		for len(out) == 0 && time.Now().Before(deadline) {
			ev, ok, err := c.pollEvent()
			if err != nil {
				return nil, false, err
			}
			if !ok {
				elapsed := time.Since(encStart)
				if c.needInput > 0 && elapsed >= 4*time.Millisecond {
					// MFT requires lookahead input before emitting Frame 0.
					break
				}
				if elapsed < 1500*time.Microsecond {
					runtime.Gosched()
				} else {
					time.Sleep(500 * time.Microsecond)
				}
				continue
			}
			switch ev {
			case meTransformNeedInput:
				c.needInput++
			case meTransformHaveOutput:
				if b, k, _ := c.pullOutput(); len(b) > 0 {
					out = append(out, b...)
					key = key || k
				}
			}
		}
		return out, key, nil
	}

	// Synchronous MFT path.
	hr := comCall(c.mft, vtMFTProcessInput, uintptr(c.inID), uintptr(sample), 0)
	if uint32(hr) == mfErrNotAccepting {
		if b, k, _ := c.pullOutput(); len(b) > 0 {
			out = append(out, b...)
			key = key || k
		}
		hr = comCall(c.mft, vtMFTProcessInput, uintptr(c.inID), uintptr(sample), 0)
	}
	if failed(hr) {
		return nil, false, fmt.Errorf("ProcessInput: %#x", uint32(hr))
	}
	for {
		b, k, more := c.pullOutput()
		if len(b) > 0 {
			out = append(out, b...)
			key = key || k
		}
		if !more {
			break
		}
	}
	return out, key, nil
}

const (
	mfEventFlagNoWait      = 0x00000001
	mfErrNoEventsAvailable = 0xC00D3E80
)

func (c *h264Capturer) pollEvent() (uint32, bool, error) {
	var ev unsafe.Pointer
	hr := comCall(c.evGen, vtEventGenGetEvent, mfEventFlagNoWait, uintptr(unsafe.Pointer(&ev)))
	if uint32(hr) == mfErrNoEventsAvailable {
		return 0, false, nil
	}
	if failed(hr) {
		return 0, false, fmt.Errorf("GetEvent: %#x", uint32(hr))
	}
	var et uint32
	comCall(ev, vtEventGetType, uintptr(unsafe.Pointer(&et)))
	release(&ev)
	return et, true, nil
}

func (c *h264Capturer) pullOutput() ([]byte, bool, bool) {
	var odb mftOutputDataBuffer
	odb.StreamID = c.outID
	var allocSample unsafe.Pointer
	if !c.provOut {
		var buf unsafe.Pointer
		pMFCreateSample.Call(uintptr(unsafe.Pointer(&allocSample)))
		pMFCreateMemoryBuffer.Call(uintptr(c.outSize), uintptr(unsafe.Pointer(&buf)))
		if allocSample != nil && buf != nil {
			comCall(allocSample, vtSampleAddBuffer, uintptr(buf))
			odb.Sample = allocSample
		}
		release(&buf)
	}
	var status uint32
	hr := comCall(c.mft, vtMFTProcessOutput, 0, 1, uintptr(unsafe.Pointer(&odb)), uintptr(unsafe.Pointer(&status)))
	runtime.KeepAlive(status)
	release(&odb.Events)
	if uint32(hr) == mfErrTransformStreamChange {
		release(&allocSample)
		c.renegotiateOutput()
		return nil, false, true
	}
	if failed(hr) {
		release(&allocSample)
		return nil, false, false
	}
	sample := odb.Sample
	var data []byte
	var key bool
	if sample != nil {
		if v, ok := attrGetUINT32(sample, &mfSampleExtensionCleanPoint); ok && v != 0 {
			key = true
		}
		var mb unsafe.Pointer
		if !failed(comCall(sample, vtSampleConvertToContiguous, uintptr(unsafe.Pointer(&mb)))) && mb != nil {
			var p *byte
			var curLen uint32
			if !failed(comCall(mb, vtBufLock, uintptr(unsafe.Pointer(&p)), 0, uintptr(unsafe.Pointer(&curLen)))) && p != nil && curLen > 0 {
				data = append([]byte(nil), unsafe.Slice(p, curLen)...)
				comCall(mb, vtBufUnlock)
			}
			release(&mb)
		}
		if c.provOut {
			release(&sample)
		}
	}
	release(&allocSample)
	if !key && isH264KeyFrame(data) {
		key = true
	}
	return data, key, !c.isAsync
}

func (c *h264Capturer) renegotiateOutput() {
	var mt unsafe.Pointer
	if !failed(comCall(c.mft, vtMFTGetOutputAvailableType, uintptr(c.outID), 0, uintptr(unsafe.Pointer(&mt)))) && mt != nil {
		comCall(c.mft, vtMFTSetOutputType, uintptr(c.outID), uintptr(mt), 0)
		release(&mt)
	}
	var osi mftOutputStreamInfo
	comCall(c.mft, vtMFTGetOutputStreamInfo, uintptr(c.outID), uintptr(unsafe.Pointer(&osi)))
	c.provOut = osi.Flags&(mftOutputStreamProvidesSamples|mftOutputStreamCanProvideSamples) != 0
	if osi.Size > c.outSize {
		c.outSize = osi.Size
	}
}

// isH264KeyFrame scans Annex-B start codes for IDR (type 5) or SPS (type 7).
func isH264KeyFrame(b []byte) bool {
	for i := 0; i+4 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 {
			nal := -1
			if b[i+2] == 1 {
				nal = int(b[i+3] & 0x1F)
				i += 3
			} else if b[i+2] == 0 && b[i+3] == 1 && i+4 < len(b) {
				nal = int(b[i+4] & 0x1F)
				i += 4
			}
			if nal == 5 || nal == 7 {
				return true
			}
		}
	}
	return false
}

func (c *h264Capturer) closeEncoder() {
	if c.mft != nil && c.streaming {
		comCall(c.mft, vtMFTProcessMessage, mftMessageNotifyEndStreaming, 0)
		comCall(c.mft, vtMFTProcessMessage, mftMessageCommandFlush, 0)
	}
	c.streaming = false
	c.hwD3D = false
	release(&c.evGen)
	release(&c.codec)
	release(&c.mft)
	if c.devMgr != nil && c.devHandle != 0 {
		comCall(c.devMgr, vtDXGIMgrCloseDeviceHandle, c.devHandle)
		c.devHandle = 0
	}
	release(&c.devMgr)
	if c.act != nil {
		comCall(c.act, vtShutdownObject)
		release(&c.act)
	}
}

func (c *h264Capturer) Close() {
	c.closeEncoder()
	if c.shdr != nil {
		c.shdr.close()
		c.shdr = nil
	}
	if c.vp != nil {
		c.vp.close()
		c.vp = nil
	}
	release(&c.stageTex)
	for i := range c.nv12Tex {
		release(&c.nv12Tex[i])
	}
	release(&c.deskTex)
	release(&c.dupl)
	release(&c.ctx)
	release(&c.device)
}
