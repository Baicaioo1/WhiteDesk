//go:build windows

package win

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"landesk/internal/platform"
	"landesk/internal/proto"
)

// DXGI Desktop Duplication: the desktop image is taken directly from the GPU
// (1-3 ms per frame) and only when something changed, instead of GDI BitBlt
// which reads back the whole screen every time (30-100+ ms on Win10/11).

var (
	dxgiDLL  = syscall.NewLazyDLL("dxgi.dll")
	d3d11DLL = syscall.NewLazyDLL("d3d11.dll")

	pCreateDXGIFactory1 = dxgiDLL.NewProc("CreateDXGIFactory1")
	pD3D11CreateDevice  = d3d11DLL.NewProc("D3D11CreateDevice")
)

type guid struct {
	D1 uint32
	D2 uint16
	D3 uint16
	D4 [8]byte
}

var (
	iidIDXGIFactory1  = guid{0x770aae78, 0xf26f, 0x4dba, [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
	iidIDXGIOutput1   = guid{0x00cddea8, 0x939b, 0x4b83, [8]byte{0xa3, 0x40, 0xa6, 0x85, 0x22, 0x66, 0x66, 0xcc}}
	iidIDXGIOutput5   = guid{0x80a07424, 0xab52, 0x42eb, [8]byte{0x83, 0x3c, 0x0c, 0x42, 0xfd, 0x28, 0x2d, 0x98}}
	iidID3D11Texture2 = guid{0x6f15aaf2, 0xd208, 0x4e89, [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}}
)

const (
	dxgiErrWaitTimeout = 0x887A0027
	dxgiFormatRGBA16F  = 10
	dxgiFormatRGB10A2  = 24
	dxgiFormatBGRA     = 87
	d3d11UsageDefault  = 0
	d3d11UsageStaging  = 3
	d3d11CPUAccessRead = 0x20000
	d3d11MapRead       = 1

	// vtable indices
	vtRelease                 = 2
	vtQueryInterface          = 0
	vtFactoryEnumAdapters     = 7
	vtAdapterEnumOutputs      = 7
	vtAdapterGetDesc          = 8
	vtOutputGetDesc           = 7
	vtOutput1DuplicateOutput  = 22
	vtOutput5DuplicateOutput1 = 26
	vtDuplGetDesc             = 7
	vtDuplAcquireNextFrame    = 8
	vtDuplMapDesktopSurface   = 12
	vtDuplUnMapDesktopSurface = 13
	vtDuplReleaseFrame        = 14
	vtDeviceCreateTexture2D   = 5
	vtCtxMap                  = 14
	vtCtxUnmap                = 15
	vtCtxCopyResource         = 47
)

// comCall invokes a COM interface method by vtable index with zero heap
// allocations so the Go GC cannot run between uintptr(unsafe.Pointer(...))
// evaluation at the call site and syscall.SyscallN execution.
func comCall(obj unsafe.Pointer, idx int, args ...uintptr) uintptr {
	if obj == nil {
		return 0x80004003 // E_POINTER
	}
	vt := *(*unsafe.Pointer)(obj)
	if vt == nil {
		return 0x80004003
	}
	fn := *(*uintptr)(unsafe.Add(vt, uintptr(idx)*unsafe.Sizeof(uintptr(0))))
	o := uintptr(obj)
	var r uintptr
	switch len(args) {
	case 0:
		r, _, _ = syscall.SyscallN(fn, o)
	case 1:
		r, _, _ = syscall.SyscallN(fn, o, args[0])
	case 2:
		r, _, _ = syscall.SyscallN(fn, o, args[0], args[1])
	case 3:
		r, _, _ = syscall.SyscallN(fn, o, args[0], args[1], args[2])
	case 4:
		r, _, _ = syscall.SyscallN(fn, o, args[0], args[1], args[2], args[3])
	case 5:
		r, _, _ = syscall.SyscallN(fn, o, args[0], args[1], args[2], args[3], args[4])
	case 6:
		r, _, _ = syscall.SyscallN(fn, o, args[0], args[1], args[2], args[3], args[4], args[5])
	case 7:
		r, _, _ = syscall.SyscallN(fn, o, args[0], args[1], args[2], args[3], args[4], args[5], args[6])
	case 8:
		r, _, _ = syscall.SyscallN(fn, o, args[0], args[1], args[2], args[3], args[4], args[5], args[6], args[7])
	case 9:
		r, _, _ = syscall.SyscallN(fn, o, args[0], args[1], args[2], args[3], args[4], args[5], args[6], args[7], args[8])
	default:
		r, _, _ = syscall.SyscallN(fn, append([]uintptr{o}, args...)...)
	}
	runtime.KeepAlive(obj)
	return r
}

func failed(hr uintptr) bool { return int32(hr) < 0 }

func release(p *unsafe.Pointer) {
	if *p != nil {
		comCall(*p, vtRelease)
		*p = nil
	}
}

func qi(obj unsafe.Pointer, iid *guid) unsafe.Pointer {
	var out unsafe.Pointer
	if failed(comCall(obj, vtQueryInterface, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))) {
		return nil
	}
	return out
}

type dxgiAdapterDesc struct {
	Description           [128]uint16
	VendorId              uint32
	DeviceId              uint32
	SubSysId              uint32
	Revision              uint32
	DedicatedVideoMemory  uintptr
	DedicatedSystemMemory uintptr
	SharedSystemMemory    uintptr
	AdapterLuid           uint64
}

func adapterLUID(adapter unsafe.Pointer) uint64 {
	if adapter == nil {
		return 0
	}
	var d dxgiAdapterDesc
	if failed(comCall(adapter, vtAdapterGetDesc, uintptr(unsafe.Pointer(&d)))) {
		return 0
	}
	runtime.KeepAlive(d)
	return d.AdapterLuid
}

type dxgiOutputDesc struct {
	DeviceName [32]uint16
	Desktop    RECT
	Attached   int32
	Rotation   uint32
	Monitor    uintptr
}

type dxgiOutduplDesc struct {
	Width, Height   uint32
	RefreshNum      uint32
	RefreshDen      uint32
	Format          uint32
	ScanlineOrder   uint32
	Scaling         uint32
	Rotation        uint32
	DesktopInSysMem int32
}

type dxgiFrameInfo struct {
	LastPresentTime     int64
	LastMouseUpdateTime int64
	AccumulatedFrames   uint32
	RectsCoalesced      int32
	ProtectedMasked     int32
	PointerPos          POINT
	PointerVisible      int32
	TotalMetadataSize   uint32
	PointerShapeSize    uint32
}

type d3d11Texture2DDesc struct {
	Width, Height, MipLevels, ArraySize uint32
	Format                              uint32
	SampleCount, SampleQuality          uint32
	Usage, BindFlags, CPUAccess, Misc   uint32
}

type d3d11Mapped struct {
	Data       unsafe.Pointer
	RowPitch   uint32
	DepthPitch uint32
}

type dxgiMappedRect struct {
	Pitch int32
	Bits  unsafe.Pointer
}

type dxgiCapturer struct {
	mon     proto.Monitor
	device  unsafe.Pointer
	ctx     unsafe.Pointer
	dupl    unsafe.Pointer
	staging unsafe.Pointer
	sysMem  bool
	haveImg bool

	out     *dibTarget
	saved   cursorBackup
	lastKey cursorKey
}

// findDXGIOutput finds the IDXGIAdapter and IDXGIOutput for monitor m.
func findDXGIOutput(m proto.Monitor) (adapter, output unsafe.Pointer, err error) {
	if pCreateDXGIFactory1.Find() != nil || pD3D11CreateDevice.Find() != nil {
		return nil, nil, errors.New("DXGI not available")
	}
	var factory unsafe.Pointer
	if hr, _, _ := pCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iidIDXGIFactory1)), uintptr(unsafe.Pointer(&factory))); failed(hr) {
		return nil, nil, fmt.Errorf("CreateDXGIFactory1: %#x", hr)
	}
	defer release(&factory)
	for ai := 0; ; ai++ {
		if failed(comCall(factory, vtFactoryEnumAdapters, uintptr(ai), uintptr(unsafe.Pointer(&adapter)))) {
			break
		}
		for oi := 0; ; oi++ {
			if failed(comCall(adapter, vtAdapterEnumOutputs, uintptr(oi), uintptr(unsafe.Pointer(&output)))) {
				break
			}
			var d dxgiOutputDesc
			comCall(output, vtOutputGetDesc, uintptr(unsafe.Pointer(&d)))
			r := d.Desktop
			if int(r.Left) == m.X && int(r.Top) == m.Y && int(r.Right-r.Left) == m.W && int(r.Bottom-r.Top) == m.H {
				return adapter, output, nil
			}
			release(&output)
		}
		release(&adapter)
	}
	return nil, nil, errors.New("DXGI output not found for monitor")
}

// openDuplicationH264 prefers DuplicateOutput1 with BGRA8 + RGBA16F so HDR /
// ACM desktops are captured without DWM highlight clipping and tone-mapped
// accurately by our HLSL shader using the monitor's exact SDR white level.
func openDuplicationH264(device, output unsafe.Pointer) (dupl unsafe.Pointer, dd dxgiOutduplDesc, err error) {
	if o5 := qi(output, &iidIDXGIOutput5); o5 != nil {
		formats := [2]uint32{dxgiFormatBGRA, dxgiFormatRGBA16F}
		hr := comCall(o5, vtOutput5DuplicateOutput1, uintptr(device), 0, uintptr(len(formats)), uintptr(unsafe.Pointer(&formats[0])), uintptr(unsafe.Pointer(&dupl)))
		runtime.KeepAlive(formats)
		release(&o5)
		if !failed(hr) && dupl != nil {
			comCall(dupl, vtDuplGetDesc, uintptr(unsafe.Pointer(&dd)))
			return dupl, dd, nil
		}
	}
	return openDuplication(device, output)
}

// openDuplication opens IDXGIOutputDuplication in standard sRGB BGRA8 format.
// Using IDXGIOutput1::DuplicateOutput lets Windows DWM automatically tone-map
// HDR / ACM desktops to accurate sRGB B8G8R8A8_UNORM instead of raw linear
// RGBA16F (which looks dark and yellow when treated as gamma-encoded SDR).
func openDuplication(device, output unsafe.Pointer) (dupl unsafe.Pointer, dd dxgiOutduplDesc, err error) {
	if o1 := qi(output, &iidIDXGIOutput1); o1 != nil {
		hr := comCall(o1, vtOutput1DuplicateOutput, uintptr(device), uintptr(unsafe.Pointer(&dupl)))
		release(&o1)
		if !failed(hr) && dupl != nil {
			comCall(dupl, vtDuplGetDesc, uintptr(unsafe.Pointer(&dd)))
			return dupl, dd, nil
		}
	}
	if o5 := qi(output, &iidIDXGIOutput5); o5 != nil {
		formats := []uint32{dxgiFormatBGRA}
		hr := comCall(o5, vtOutput5DuplicateOutput1, uintptr(device), 0, 1, uintptr(unsafe.Pointer(&formats[0])), uintptr(unsafe.Pointer(&dupl)))
		release(&o5)
		if failed(hr) || dupl == nil {
			return nil, dd, fmt.Errorf("DuplicateOutput1: %#x", uint32(hr))
		}
		comCall(dupl, vtDuplGetDesc, uintptr(unsafe.Pointer(&dd)))
		return dupl, dd, nil
	}
	return nil, dd, errors.New("IDXGIOutput1 not supported")
}

func openDXGI(m proto.Monitor) (c *dxgiCapturer, err error) {
	adapter, output, err := findDXGIOutput(m)
	if err != nil {
		return nil, err
	}
	defer release(&adapter)
	defer release(&output)

	c = &dxgiCapturer{mon: m}
	defer func() {
		if err != nil {
			c.Close()
		}
	}()
	// D3D_DRIVER_TYPE_UNKNOWN (0) is required when an adapter is given.
	if hr, _, _ := pD3D11CreateDevice.Call(uintptr(adapter), 0, 0, 0x20 /*BGRA_SUPPORT*/, 0, 0, 7,
		uintptr(unsafe.Pointer(&c.device)), 0, uintptr(unsafe.Pointer(&c.ctx))); failed(hr) {
		return nil, fmt.Errorf("D3D11CreateDevice: %#x", hr)
	}
	var dd dxgiOutduplDesc
	c.dupl, dd, err = openDuplication(c.device, output)
	if err != nil {
		return nil, err
	}
	if dd.Format != dxgiFormatBGRA || int(dd.Width) != m.W || int(dd.Height) != m.H || (dd.Rotation != 0 && dd.Rotation != 1) {
		return nil, fmt.Errorf("unsupported duplication format=%d %dx%d rot=%d", dd.Format, dd.Width, dd.Height, dd.Rotation)
	}
	c.sysMem = dd.DesktopInSysMem != 0
	td := d3d11Texture2DDesc{Width: uint32(m.W), Height: uint32(m.H), MipLevels: 1, ArraySize: 1, Format: dxgiFormatBGRA,
		SampleCount: 1, Usage: d3d11UsageStaging, CPUAccess: d3d11CPUAccessRead}
	if failed(comCall(c.device, vtDeviceCreateTexture2D, uintptr(unsafe.Pointer(&td)), 0, uintptr(unsafe.Pointer(&c.staging)))) {
		return nil, errors.New("CreateTexture2D failed")
	}
	if c.out, err = newDIBTarget(m.W, m.H); err != nil {
		return nil, err
	}
	// grab the first image (duplication delivers the full desktop first)
	for i := 0; i < 10 && !c.haveImg; i++ {
		if _, err := c.acquire(100); err != nil {
			return nil, err
		}
	}
	if !c.haveImg {
		return nil, errors.New("no initial desktop image")
	}
	return c, nil
}

func (c *dxgiCapturer) Method() string { return "DXGI" }

// acquire fetches a new desktop image into the output buffer, if any.
func (c *dxgiCapturer) acquire(timeoutMs uint32) (bool, error) {
	var info dxgiFrameInfo
	var res unsafe.Pointer
	hr := comCall(c.dupl, vtDuplAcquireNextFrame, uintptr(timeoutMs), uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&res)))
	if uint32(hr) == dxgiErrWaitTimeout {
		return false, nil
	}
	if failed(hr) {
		return false, fmt.Errorf("AcquireNextFrame: %#x", uint32(hr))
	}
	updated := info.LastPresentTime != 0 || !c.haveImg
	if updated {
		c.saved = cursorBackup{} // whole image is replaced
		if c.sysMem {
			var mr dxgiMappedRect
			if !failed(comCall(c.dupl, vtDuplMapDesktopSurface, uintptr(unsafe.Pointer(&mr)))) {
				c.copyRows(mr.Bits, int(mr.Pitch))
				comCall(c.dupl, vtDuplUnMapDesktopSurface)
			}
		} else if tex := qi(res, &iidID3D11Texture2); tex != nil {
			comCall(c.ctx, vtCtxCopyResource, uintptr(c.staging), uintptr(tex))
			release(&tex)
		}
	}
	release(&res)
	comCall(c.dupl, vtDuplReleaseFrame)
	if updated && !c.sysMem {
		var mp d3d11Mapped
		if failed(comCall(c.ctx, vtCtxMap, uintptr(c.staging), 0, d3d11MapRead, 0, uintptr(unsafe.Pointer(&mp)))) {
			return false, errors.New("Map failed")
		}
		c.copyRows(mp.Data, int(mp.RowPitch))
		comCall(c.ctx, vtCtxUnmap, uintptr(c.staging), 0)
	}
	if updated {
		c.haveImg = true
	}
	return updated, nil
}

func (c *dxgiCapturer) copyRows(src unsafe.Pointer, pitch int) {
	w4 := c.mon.W * 4
	dst := c.out.frame.Pix
	for y := 0; y < c.mon.H; y++ {
		row := unsafe.Slice((*byte)(unsafe.Add(src, y*pitch)), w4)
		copy(dst[y*w4:(y+1)*w4], row)
	}
}

func (c *dxgiCapturer) Capture() (*platform.Frame, error) {
	updated, err := c.acquire(0)
	if err != nil {
		return nil, err
	}
	// Custom cursors (not a standard system shape) are drawn into the image;
	// standard ones are rendered locally by the viewer.
	cs := currentCursor()
	key := cursorKey{cs.h, cs.x, cs.y, cs.showing && cs.id == proto.CursorCustom}
	f := c.out.frame
	if !updated && key == c.lastKey {
		f.Unchanged = true
		return &f, nil
	}
	if !updated {
		c.saved.restore(c.out)
	}
	c.out.drawCustomCursor(c.mon, &c.saved)
	c.lastKey = key
	return &f, nil
}

type cursorKey struct {
	h      uintptr
	x, y   int
	custom bool
}

func (c *dxgiCapturer) Close() {
	release(&c.staging)
	release(&c.dupl)
	release(&c.ctx)
	release(&c.device)
	if c.out != nil {
		c.out.close()
		c.out = nil
	}
}
