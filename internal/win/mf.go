//go:build windows && amd64

package win

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

var (
	mfplatDLL = syscall.NewLazyDLL("mfplat.dll")
	mfuuidDLL = syscall.NewLazyDLL("ole32.dll")

	pMFStartup                 = mfplatDLL.NewProc("MFStartup")
	pMFTEnumEx                 = mfplatDLL.NewProc("MFTEnumEx")
	pMFCreateMediaType         = mfplatDLL.NewProc("MFCreateMediaType")
	pMFCreateSample            = mfplatDLL.NewProc("MFCreateSample")
	pMFCreateMemoryBuffer      = mfplatDLL.NewProc("MFCreateMemoryBuffer")
	pMFCreateDXGIDeviceManager = mfplatDLL.NewProc("MFCreateDXGIDeviceManager")
	pMFCreateDXGISurfaceBuffer = mfplatDLL.NewProc("MFCreateDXGISurfaceBuffer")
	pCoInitializeEx            = mfuuidDLL.NewProc("CoInitializeEx")
	pCoCreateInstance          = mfuuidDLL.NewProc("CoCreateInstance")
	pCoTaskMemFree             = mfuuidDLL.NewProc("CoTaskMemFree")
)

// GUIDs for Media Foundation, CodecAPI and D3D11 Video.
var (
	iidIMFTransform           = guid{0xbf94c121, 0x5b05, 0x4e6f, [8]byte{0x80, 0x00, 0xba, 0x59, 0x89, 0x61, 0x41, 0x4d}}
	iidIMFMediaEventGenerator = guid{0x2cd0bd52, 0xbcd5, 0x4b89, [8]byte{0xb6, 0x2c, 0xea, 0xdc, 0x0c, 0x03, 0x1e, 0x7d}}
	iidICodecAPI              = guid{0x901db4c7, 0x31ce, 0x41a2, [8]byte{0x85, 0xdc, 0x8f, 0xa0, 0xbf, 0x41, 0xb8, 0xda}}
	iidIMFDXGIBuffer          = guid{0xe7174cfa, 0x1c9e, 0x48b1, [8]byte{0x88, 0x66, 0x62, 0x62, 0x26, 0xbf, 0xc2, 0x58}}
	iidID3D11Device           = guid{0xdb6f6ddb, 0xac77, 0x4e88, [8]byte{0x82, 0x53, 0x81, 0x9d, 0xf9, 0xbb, 0xf1, 0x40}}
	iidID3D10Multithread      = guid{0x9b7e4e00, 0x342c, 0x4106, [8]byte{0xa1, 0x9f, 0x4f, 0x27, 0x04, 0xf6, 0x89, 0xf0}}
	iidID3D11VideoDevice      = guid{0x10ec4d5b, 0x975a, 0x4689, [8]byte{0xb9, 0xe4, 0xd0, 0xaa, 0xc3, 0x0f, 0xe3, 0x33}}
	iidID3D11VideoContext     = guid{0x61f21c45, 0x3c0e, 0x4a74, [8]byte{0x9c, 0xea, 0x67, 0x10, 0x0d, 0x9a, 0xd5, 0xe4}}
	iidID3D11VideoContext1    = guid{0xa7f026da, 0xa5f8, 0x4487, [8]byte{0xa5, 0x64, 0x15, 0xe3, 0x43, 0x57, 0x65, 0x1e}}
	iidIDXGIDevice            = guid{0x54ec77fa, 0x1377, 0x44e6, [8]byte{0x8c, 0x32, 0x88, 0xfd, 0x5f, 0x44, 0xc8, 0x4c}}
	iidIDXGIDevice1           = guid{0x77db970f, 0x6276, 0x48ba, [8]byte{0xba, 0x28, 0x07, 0x01, 0x43, 0xb4, 0x39, 0x2c}}
	iidIDXGIAdapter           = guid{0x2411e7e1, 0x12ac, 0x4ccf, [8]byte{0xbd, 0x14, 0x97, 0x98, 0xe8, 0x53, 0x4d, 0xc0}}
	iidIDXGIFactory2          = guid{0x50c83a1c, 0xe072, 0x4c48, [8]byte{0x87, 0xb0, 0x36, 0x30, 0xfa, 0x36, 0xa6, 0xd0}}
	iidIDXGIFactory5          = guid{0x7632e1f5, 0xee65, 0x4dca, [8]byte{0x87, 0xfd, 0x84, 0xcd, 0x75, 0xf8, 0x83, 0x8d}}

	mftCategoryVideoEncoder = guid{0xf79eac7d, 0xe545, 0x4387, [8]byte{0xbd, 0xee, 0xd6, 0x47, 0xd7, 0xbd, 0xe4, 0x2a}}
	mftCategoryVideoDecoder = guid{0xd6c02d4b, 0x6833, 0x45b4, [8]byte{0x97, 0x1a, 0x05, 0xa4, 0xb0, 0x4b, 0xab, 0x91}}
	clsidCMSH264DecoderMFT  = guid{0x62ce7e72, 0x4c71, 0x4d20, [8]byte{0xb1, 0x5d, 0x45, 0x28, 0x31, 0xa8, 0x7d, 0x9d}}

	mfMediaTypeVideo  = guid{0x73646976, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}
	mfVideoFormatH264 = guid{0x34363248, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}
	mfVideoFormatNV12 = guid{0x3231564e, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}

	mfMTMajorType        = guid{0x48eba18e, 0xf8c9, 0x4687, [8]byte{0xbf, 0x11, 0x0a, 0x74, 0xc9, 0xf9, 0x6a, 0x8f}}
	mfMTSubtype          = guid{0xf7e34c9a, 0x42e8, 0x4714, [8]byte{0xb7, 0x4b, 0xcb, 0x29, 0xd7, 0x2c, 0x35, 0xe5}}
	mfMTFrameSize        = guid{0x1652c33d, 0xd6b2, 0x4012, [8]byte{0xb8, 0x34, 0x72, 0x03, 0x08, 0x49, 0xa3, 0x7d}}
	mfMTFrameRate        = guid{0xc459a2e8, 0x3d2c, 0x4e44, [8]byte{0xb1, 0x32, 0xfe, 0xe5, 0x15, 0x6c, 0x7b, 0xb0}}
	mfMTPixelAspectRatio = guid{0xc6376a1e, 0x8d0a, 0x4027, [8]byte{0xbe, 0x45, 0x6d, 0x9a, 0x0a, 0xd3, 0x9b, 0xb6}}
	mfMTAvgBitrate       = guid{0x20332624, 0xfb0d, 0x4d9e, [8]byte{0xbd, 0x0d, 0xcb, 0xf6, 0x78, 0x6c, 0x10, 0x2e}}
	mfMTInterlaceMode    = guid{0xe2724bb8, 0xe676, 0x4806, [8]byte{0xb4, 0xb2, 0xa8, 0xd6, 0xef, 0xb4, 0x4c, 0xcd}}
	mfMTMPEG2Profile     = guid{0xad76a80b, 0x2d5c, 0x4e0b, [8]byte{0xb3, 0x75, 0x64, 0xe5, 0x20, 0x13, 0x70, 0x36}}
	mfMTMPEG2Level       = guid{0x96f66574, 0x11c5, 0x4015, [8]byte{0x86, 0x66, 0xbf, 0xf5, 0x16, 0x43, 0x6d, 0xa7}}

	mfTransformAsync            = guid{0xf81a699a, 0x649a, 0x497d, [8]byte{0x8c, 0x73, 0x29, 0xf8, 0xfe, 0xd6, 0xad, 0x7a}}
	mfTransformAsyncUnlock      = guid{0xe5666d6b, 0x3422, 0x4eb6, [8]byte{0xa4, 0x21, 0xda, 0x7d, 0xb1, 0xf8, 0xe2, 0x07}}
	mftSupportDynamicFormat     = guid{0x53476a11, 0x3f13, 0x49fb, [8]byte{0xac, 0x42, 0xee, 0x27, 0x33, 0xc9, 0x67, 0x41}}
	mfLowLatency                = guid{0x9c27891a, 0xed7a, 0x40e1, [8]byte{0x88, 0xe8, 0xb2, 0x27, 0x27, 0xa0, 0x24, 0xee}}
	mfSampleExtensionCleanPoint = guid{0x9cdf01d8, 0xa0f0, 0x43ba, [8]byte{0xb0, 0x77, 0xea, 0xa0, 0x6c, 0xbd, 0x72, 0x8a}}
	mftFriendlyNameAttribute    = guid{0x314ffbae, 0x5b41, 0x4c95, [8]byte{0x9c, 0x19, 0x4e, 0x7d, 0x58, 0x6f, 0xac, 0xe3}}
	mftEnumHardwareUrlAttribute = guid{0x2fb866ac, 0xb078, 0x4942, [8]byte{0xab, 0x6c, 0x00, 0x3d, 0x05, 0xcd, 0xa6, 0x74}}
	mftEnumAdapterLUID          = guid{0x1d39518c, 0xe220, 0x4da8, [8]byte{0x80, 0x7f, 0xba, 0x17, 0x25, 0x52, 0xd6, 0xb1}}

	codecAPIAVLowLatencyMode          = guid{0x9c27891a, 0xed7a, 0x40e1, [8]byte{0x88, 0xe8, 0xb2, 0x27, 0x27, 0xa0, 0x24, 0xee}}
	codecAPIAVEncCommonRateControl    = guid{0x1c0608e9, 0x370c, 0x4710, [8]byte{0x8a, 0x58, 0xcb, 0x61, 0x81, 0xc4, 0x24, 0x23}}
	codecAPIAVEncCommonQuality        = guid{0xfcbf57a3, 0x7ea5, 0x4b0c, [8]byte{0x96, 0x44, 0x69, 0xb4, 0x0c, 0x39, 0xc3, 0x91}}
	codecAPIAVEncCommonMeanBitRate    = guid{0xf7222374, 0x2144, 0x4815, [8]byte{0xb5, 0x50, 0xa3, 0x7f, 0x8e, 0x12, 0xee, 0x52}}
	codecAPIAVEncCommonMaxBitRate     = guid{0x9651eae4, 0x39b9, 0x4ebf, [8]byte{0x85, 0xef, 0xd7, 0xf4, 0x44, 0xec, 0x74, 0x65}}
	codecAPIAVEncMPVGOPSize           = guid{0x95f31b26, 0x95a4, 0x41aa, [8]byte{0x93, 0x03, 0x24, 0x6a, 0x7f, 0xc6, 0xee, 0xf1}}
	codecAPIAVEncMPVDefaultBPicCount  = guid{0x8d390aac, 0xdc5c, 0x4200, [8]byte{0xb5, 0x7f, 0x81, 0x4d, 0x04, 0xba, 0xba, 0xb2}}
	codecAPIAVEncVideoForceKeyFrame   = guid{0x398c1b98, 0x8353, 0x475a, [8]byte{0x9e, 0xf2, 0x8f, 0x26, 0x5d, 0x26, 0x03, 0x45}}
	codecAPIAVEncCommonQualityVsSpeed = guid{0x98332df8, 0x03cd, 0x476b, [8]byte{0x89, 0xfa, 0x3f, 0x9e, 0x44, 0x2d, 0xec, 0x9f}}
	codecAPIAVEncVideoMaxQP           = guid{0x3daf6f66, 0xa6a7, 0x45e0, [8]byte{0xa8, 0xe5, 0xf2, 0x74, 0x3f, 0x46, 0xa3, 0xa2}}
)

const (
	mfVersion = 0x00020070 // MF_VERSION for Win7+

	mftEnumFlagSyncMFT       = 0x00000001
	mftEnumFlagAsyncMFT      = 0x00000002
	mftEnumFlagHardware      = 0x00000004
	mftEnumFlagSortAndFilter = 0x00000040

	mftMessageCommandFlush         = 0x00000000
	mftMessageCommandDrain         = 0x00000001
	mftMessageSetD3DManager        = 0x00000002
	mftMessageNotifyBeginStreaming = 0x10000000
	mftMessageNotifyEndStreaming   = 0x10000001
	mftMessageNotifyStartOfStream  = 0x10000003

	mftOutputStreamProvidesSamples   = 0x00000100
	mftOutputStreamCanProvideSamples = 0x00000200

	mfErrTransformNeedMoreInput = 0xC00D6D72
	mfErrTransformStreamChange  = 0xC00D6D61
	mfErrNotAccepting           = 0xC00D36B5

	meTransformNeedInput  = 601
	meTransformHaveOutput = 602

	dxgiFormatNV12 = 103

	d3d11BindShaderResource = 0x8
	d3d11BindRenderTarget   = 0x20
	d3d11BindVideoEncoder   = 0x800

	// IMFAttributes vtable
	vtAttrGetUINT32          = 7
	vtAttrGetUINT64          = 8
	vtAttrGetGUID            = 10
	vtAttrGetAllocatedString = 13
	vtAttrSetUINT32          = 21
	vtAttrSetUINT64          = 22
	vtAttrSetGUID            = 24

	// IMFActivate vtable
	vtActivateObject = 33
	vtShutdownObject = 34

	// IMFTransform vtable
	vtMFTGetStreamIDs           = 5
	vtMFTGetOutputStreamInfo    = 7
	vtMFTGetAttributes          = 8
	vtMFTGetInputAvailableType  = 13
	vtMFTGetOutputAvailableType = 14
	vtMFTSetInputType           = 15
	vtMFTSetOutputType          = 16
	vtMFTProcessMessage         = 23
	vtMFTProcessInput           = 24
	vtMFTProcessOutput          = 25

	// IMFMediaEventGenerator / IMFMediaEvent
	vtEventGenGetEvent = 3
	vtEventGetType     = 33

	// IMFSample vtable
	vtSampleSetSampleTime       = 36
	vtSampleSetSampleDuration   = 38
	vtSampleConvertToContiguous = 41
	vtSampleAddBuffer           = 42

	// IMFMediaBuffer vtable
	vtBufLock             = 3
	vtBufUnlock           = 4
	vtBufSetCurrentLength = 6

	// IMFDXGIBuffer vtable
	vtDXGIBufGetResource    = 3
	vtDXGIBufGetSubresource = 4

	// IMFDXGIDeviceManager vtable
	vtDXGIMgrCloseDeviceHandle = 3
	vtDXGIMgrLockDevice        = 5
	vtDXGIMgrOpenDeviceHandle  = 6
	vtDXGIMgrResetDevice       = 7
	vtDXGIMgrUnlockDevice      = 9

	// ICodecAPI vtable
	vtCodecAPISetValue = 9

	// ID3D10Multithread vtable
	vtMTSetProtected = 5

	// ID3D11Device & Context extras
	vtDeviceCreateRenderTargetView = 9
	vtCtxCopySubresourceRegion     = 46
	vtCtxUpdateSubresource         = 48
	vtCtxClearRenderTargetView     = 50
	vtCtxFlush                     = 111

	// ID3D11VideoDevice vtable
	vtVideoDevCreateProcessor  = 4
	vtVideoDevCreateInputView  = 8
	vtVideoDevCreateOutputView = 9
	vtVideoDevCreateProcEnum   = 10

	// ID3D11VideoContext / ID3D11VideoContext1 vtable
	vtVideoCtxSetOutputTargetRect   = 13
	vtVideoCtxSetOutputColorSpace   = 15
	vtVideoCtxSetStreamFrameFormat  = 27
	vtVideoCtxSetStreamColorSpace   = 28
	vtVideoCtxSetStreamSourceRect   = 30
	vtVideoCtxSetStreamDestRect     = 31
	vtVideoCtxSetStreamAutoProcMode = 37
	vtVideoCtxProcessorBlt          = 53
	vtVideoCtx1SetOutputColorSpace1 = 59
	vtVideoCtx1SetStreamColorSpace1 = 63

	// DXGI_COLOR_SPACE_TYPE values (from dxgicommon.h):
	//   0 = DXGI_COLOR_SPACE_RGB_FULL_G22_NONE_P709    (sRGB 0-255 desktop RGB)
	//   8 = DXGI_COLOR_SPACE_YCBCR_STUDIO_G22_LEFT_P709 (H.264 standard NV12 16-235 BT.709)
	//  (Note: 12 is HDR10 G2084 PQ, which caused severe highlight clipping!)
	dxgiColorSpaceRGBFullG22NoneP709    = 0
	dxgiColorSpaceYCbCrStudioG22Left709 = 8

	// IDXGIDevice / IDXGIDevice1 / IDXGIAdapter / IDXGIFactory2 / IDXGIFactory5 / IDXGISwapChain1
	vtDXGIDeviceGetAdapter        = 7
	vtDXGIDeviceSetGPUPriority    = 10
	vtDXGIDevice1SetMaxLatency    = 12
	vtDXGIObjectGetParent         = 6
	vtFactory2CreateSwapChainHwnd = 15
	vtFactory5CheckFeatureSupport = 28
	vtSwapChainPresent            = 8
	vtSwapChainGetBuffer          = 9
	vtSwapChainResizeBuffers      = 13
)

type mftRegisterTypeInfo struct {
	MajorType guid
	SubType   guid
}

type mftOutputStreamInfo struct {
	Flags     uint32
	Size      uint32
	Alignment uint32
}

type mftOutputDataBuffer struct {
	StreamID uint32
	_        uint32
	Sample   unsafe.Pointer
	Status   uint32
	_        uint32
	Events   unsafe.Pointer
}

type variant struct {
	Vt   uint16
	R1   uint16
	R2   uint16
	R3   uint16
	Val  uint64
	Val2 uint64
}

const (
	vtUI4  = 19
	vtBool = 11
)

var (
	mfOnce sync.Once
	mfErr  error
)

func initMF() error {
	mfOnce.Do(func() {
		if pMFStartup.Find() != nil {
			mfErr = errors.New("mfplat.dll not available")
			return
		}
		pCoInitializeEx.Call(0, 0) // COINIT_MULTITHREADED
		if hr, _, _ := pMFStartup.Call(mfVersion, 0); failed(hr) {
			mfErr = fmt.Errorf("MFStartup: %#x", uint32(hr))
		}
	})
	return mfErr
}

func pack2U32(hi, lo uint32) uint64 { return (uint64(hi) << 32) | uint64(lo) }

func attrSetGUID(obj unsafe.Pointer, k, v *guid) uintptr {
	return comCall(obj, vtAttrSetGUID, uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(v)))
}

func attrSetUINT32(obj unsafe.Pointer, k *guid, v uint32) uintptr {
	return comCall(obj, vtAttrSetUINT32, uintptr(unsafe.Pointer(k)), uintptr(v))
}

func attrSetUINT64(obj unsafe.Pointer, k *guid, v uint64) uintptr {
	return comCall(obj, vtAttrSetUINT64, uintptr(unsafe.Pointer(k)), uintptr(v))
}

func attrGetUINT32(obj unsafe.Pointer, k *guid) (uint32, bool) {
	var v uint32
	if failed(comCall(obj, vtAttrGetUINT32, uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(&v)))) {
		return 0, false
	}
	return v, true
}

func attrGetUINT64(obj unsafe.Pointer, k *guid) (uint64, bool) {
	var v uint64
	if failed(comCall(obj, vtAttrGetUINT64, uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(&v)))) {
		return 0, false
	}
	return v, true
}

func attrGetGUID(obj unsafe.Pointer, k *guid) (guid, bool) {
	var g guid
	if failed(comCall(obj, vtAttrGetGUID, uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(&g)))) {
		return g, false
	}
	return g, true
}

func attrGetString(obj unsafe.Pointer, k *guid) string {
	var ptr *uint16
	var n uint32
	if failed(comCall(obj, vtAttrGetAllocatedString, uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&n)))) || ptr == nil {
		return ""
	}
	defer pCoTaskMemFree.Call(uintptr(unsafe.Pointer(ptr)))
	return syscall.UTF16ToString(unsafe.Slice(ptr, n+1))
}

func codecSetUI4(codec unsafe.Pointer, k *guid, val uint32) bool {
	if codec == nil {
		return false
	}
	v := variant{Vt: vtUI4, Val: uint64(val)}
	hr := comCall(codec, vtCodecAPISetValue, uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(&v)))
	runtime.KeepAlive(v)
	return !failed(hr)
}

func tuneLowLatencyDXGIDevice(dev unsafe.Pointer) {
	if d1 := qi(dev, &iidIDXGIDevice1); d1 != nil {
		var pri int32 = 7
		comCall(d1, vtDXGIDeviceSetGPUPriority, uintptr(uint32(pri)))
		comCall(d1, vtDXGIDevice1SetMaxLatency, 1) // cap GPU render queue to 1 frame!
		release(&d1)
	}
}

func codecSetBool(codec unsafe.Pointer, k *guid, on bool) bool {
	if codec == nil {
		return false
	}
	val := uint64(0)
	if on {
		val = 0xFFFF // VARIANT_TRUE (-1 as int16)
	}
	v := variant{Vt: vtBool, Val: val}
	hr := comCall(codec, vtCodecAPISetValue, uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(&v)))
	runtime.KeepAlive(v)
	return !failed(hr)
}

// codecSetLowLatency enables zero-reorder low-latency mode across both encoders
// and CMSH264DecoderMFT (which uniquely requires VT_UI4=1 instead of VT_BOOL!).
func codecSetLowLatency(mft, codec unsafe.Pointer) {
	if mft != nil {
		var attrs unsafe.Pointer
		if !failed(comCall(mft, vtMFTGetAttributes, uintptr(unsafe.Pointer(&attrs)))) && attrs != nil {
			attrSetUINT32(attrs, &mfLowLatency, 1)
			release(&attrs)
		}
	}
	if codec != nil {
		if !codecSetBool(codec, &codecAPIAVLowLatencyMode, true) {
			codecSetUI4(codec, &codecAPIAVLowLatencyMode, 1)
		} else {
			codecSetUI4(codec, &codecAPIAVLowLatencyMode, 1)
		}
	}
}

func enableMultithread(dev unsafe.Pointer) {
	if mt := qi(dev, &iidID3D10Multithread); mt != nil {
		comCall(mt, vtMTSetProtected, 1)
		release(&mt)
	}
}

// ---- D3D11 GPU Video Processor (RGB/HDR <-> NV12 + Hardware Scaling) ----

type d3dVideoProcDesc struct {
	InputFrameFormat uint32
	InputFPSNum      uint32
	InputFPSDen      uint32
	InputWidth       uint32
	InputHeight      uint32
	OutputFPSNum     uint32
	OutputFPSDen     uint32
	OutputWidth      uint32
	OutputHeight     uint32
	Usage            uint32
}

type d3dVPIVDesc struct {
	FourCC        uint32
	ViewDimension uint32 // 1 = TEXTURE2D
	MipSlice      uint32
	ArraySlice    uint32
}

type d3dVPOVDesc struct {
	ViewDimension uint32 // 1 = TEXTURE2D
	MipSlice      uint32
	FirstSlice    uint32
	ArraySize     uint32
}

type d3dVPStream struct {
	Enable              int32
	OutputIndex         uint32
	InputFrameOrField   uint32
	PastFrames          uint32
	FutureFrames        uint32
	_                   uint32
	PastSurfaces        unsafe.Pointer
	InputSurface        unsafe.Pointer
	FutureSurfaces      unsafe.Pointer
	PastSurfacesRight   unsafe.Pointer
	InputSurfaceRight   unsafe.Pointer
	FutureSurfacesRight unsafe.Pointer
}

// videoProcessor wraps ID3D11VideoProcessor for zero-copy GPU color space
// conversion and scaling with exact BT.709 / sRGB color fidelity.
type videoProcessor struct {
	vdev  unsafe.Pointer
	vctx  unsafe.Pointer
	vctx1 unsafe.Pointer
	enum  unsafe.Pointer
	proc  unsafe.Pointer
	inW   int
	inH   int
	outW  int
	outH  int
	inCS  uint32
	outCS uint32
}

func legacyColorSpace(dxgiCS uint32) uint32 {
	if dxgiCS == dxgiColorSpaceYCbCrStudioG22Left709 {
		// Usage=0, RGB_Range=0, YCbCr_Matrix=1(BT.709), Nominal_Range=1(16-235)
		return (1 << 2) | (1 << 4)
	}
	// Usage=0, RGB_Range=0(0-255), YCbCr_Matrix=1(BT.709), Nominal_Range=2(0-255)
	return (1 << 2) | (2 << 4)
}

func newVideoProcessor(dev, ctx unsafe.Pointer, inW, inH, outW, outH, fps int, inCS, outCS uint32) (*videoProcessor, error) {
	vp := &videoProcessor{inW: inW, inH: inH, outW: outW, outH: outH, inCS: inCS, outCS: outCS}
	vp.vdev = qi(dev, &iidID3D11VideoDevice)
	vp.vctx = qi(ctx, &iidID3D11VideoContext)
	if vp.vdev == nil || vp.vctx == nil {
		vp.close()
		return nil, errors.New("ID3D11VideoDevice not supported")
	}
	vp.vctx1 = qi(ctx, &iidID3D11VideoContext1)
	if fps <= 0 {
		fps = 60
	}
	desc := d3dVideoProcDesc{
		InputFPSNum: uint32(fps), InputFPSDen: 1,
		InputWidth: uint32(inW), InputHeight: uint32(inH),
		OutputFPSNum: uint32(fps), OutputFPSDen: 1,
		OutputWidth: uint32(outW), OutputHeight: uint32(outH),
		Usage: 1, // D3D11_VIDEO_USAGE_OPTIMAL_SPEED
	}
	if failed(comCall(vp.vdev, vtVideoDevCreateProcEnum, uintptr(unsafe.Pointer(&desc)), uintptr(unsafe.Pointer(&vp.enum)))) {
		vp.close()
		return nil, errors.New("CreateVideoProcessorEnumerator failed")
	}
	if failed(comCall(vp.vdev, vtVideoDevCreateProcessor, uintptr(vp.enum), 0, uintptr(unsafe.Pointer(&vp.proc)))) {
		vp.close()
		return nil, errors.New("CreateVideoProcessor failed")
	}
	comCall(vp.vctx, vtVideoCtxSetStreamFrameFormat, uintptr(vp.proc), 0, 0 /*PROGRESSIVE*/)
	comCall(vp.vctx, vtVideoCtxSetStreamAutoProcMode, uintptr(vp.proc), 0, 0 /*FALSE*/)
	vp.applyColorSpace()
	return vp, nil
}

func (vp *videoProcessor) applyColorSpace() {
	inLegacy := legacyColorSpace(vp.inCS)
	outLegacy := legacyColorSpace(vp.outCS)
	comCall(vp.vctx, vtVideoCtxSetStreamColorSpace, uintptr(vp.proc), 0, uintptr(unsafe.Pointer(&inLegacy)))
	comCall(vp.vctx, vtVideoCtxSetOutputColorSpace, uintptr(vp.proc), uintptr(unsafe.Pointer(&outLegacy)))
	if vp.vctx1 != nil {
		comCall(vp.vctx1, vtVideoCtx1SetStreamColorSpace1, uintptr(vp.proc), 0, uintptr(vp.inCS))
		comCall(vp.vctx1, vtVideoCtx1SetOutputColorSpace1, uintptr(vp.proc), uintptr(vp.outCS))
	}
}

// blt converts/scales srcTex[srcSub] (cropped to srcRect) into dstTex (at dstRect).
func (vp *videoProcessor) blt(srcTex unsafe.Pointer, srcSub uint32, srcRect *RECT, dstTex unsafe.Pointer, dstRect *RECT) error {
	ivd := d3dVPIVDesc{ViewDimension: 1, ArraySlice: srcSub}
	var inView unsafe.Pointer
	if hr := comCall(vp.vdev, vtVideoDevCreateInputView, uintptr(srcTex), uintptr(vp.enum), uintptr(unsafe.Pointer(&ivd)), uintptr(unsafe.Pointer(&inView))); failed(hr) {
		return fmt.Errorf("CreateVideoProcessorInputView: %#x", uint32(hr))
	}
	defer release(&inView)

	ovd := d3dVPOVDesc{ViewDimension: 1}
	var outView unsafe.Pointer
	if hr := comCall(vp.vdev, vtVideoDevCreateOutputView, uintptr(dstTex), uintptr(vp.enum), uintptr(unsafe.Pointer(&ovd)), uintptr(unsafe.Pointer(&outView))); failed(hr) {
		return fmt.Errorf("CreateVideoProcessorOutputView: %#x", uint32(hr))
	}
	defer release(&outView)

	if srcRect != nil {
		comCall(vp.vctx, vtVideoCtxSetStreamSourceRect, uintptr(vp.proc), 0, 1, uintptr(unsafe.Pointer(srcRect)))
	} else {
		comCall(vp.vctx, vtVideoCtxSetStreamSourceRect, uintptr(vp.proc), 0, 0, 0)
	}
	if dstRect != nil {
		comCall(vp.vctx, vtVideoCtxSetOutputTargetRect, uintptr(vp.proc), 1, uintptr(unsafe.Pointer(dstRect)))
		comCall(vp.vctx, vtVideoCtxSetStreamDestRect, uintptr(vp.proc), 0, 1, uintptr(unsafe.Pointer(dstRect)))
	} else {
		comCall(vp.vctx, vtVideoCtxSetOutputTargetRect, uintptr(vp.proc), 0, 0)
		comCall(vp.vctx, vtVideoCtxSetStreamDestRect, uintptr(vp.proc), 0, 0, 0)
	}
	vp.applyColorSpace()
	st := d3dVPStream{Enable: 1, InputSurface: inView}
	if hr := comCall(vp.vctx, vtVideoCtxProcessorBlt, uintptr(vp.proc), uintptr(outView), 0, 1, uintptr(unsafe.Pointer(&st))); failed(hr) {
		return fmt.Errorf("VideoProcessorBlt: %#x", uint32(hr))
	}
	return nil
}

func (vp *videoProcessor) close() {
	release(&vp.proc)
	release(&vp.enum)
	release(&vp.vctx1)
	release(&vp.vctx)
	release(&vp.vdev)
}
