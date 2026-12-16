//go:build windows && amd64

package win

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	d3dCompilerDLL = syscall.NewLazyDLL("d3dcompiler_47.dll")
	pD3DCompile    = d3dCompilerDLL.NewProc("D3DCompile")

	pGetDisplayConfigBufferSizes = user32.NewProc("GetDisplayConfigBufferSizes")
	pQueryDisplayConfig          = user32.NewProc("QueryDisplayConfig")
	pDisplayConfigGetDeviceInfo  = user32.NewProc("DisplayConfigGetDeviceInfo")
)

const (
	dxgiFormatR8G8Unorm = 49
	dxgiFormatR8Unorm   = 61

	d3d11BindConstantBuffer = 0x4

	// ID3D11Device shader/view vtable indices
	vtDeviceCreateBuffer       = 3
	vtDeviceCreateSRV          = 7
	vtDeviceCreateVertexShader = 12
	vtDeviceCreatePixelShader  = 15
	vtDeviceCreateSamplerState = 23

	// ID3D11DeviceContext 3D pipeline vtable indices
	vtCtxVSSetConstantBufs  = 7
	vtCtxPSSetSRVs          = 8
	vtCtxPSSetShader        = 9
	vtCtxPSSetSamplers      = 10
	vtCtxVSSetShader        = 11
	vtCtxDraw               = 13
	vtCtxPSSetConstantBufs  = 16
	vtCtxIASetTopology      = 24
	vtCtxOMSetRenderTargets = 33
	vtCtxRSSetViewports     = 44
)

type d3d11BufferDesc struct {
	ByteWidth           uint32
	Usage               uint32
	BindFlags           uint32
	CPUAccessFlags      uint32
	MiscFlags           uint32
	StructureByteStride uint32
}

type d3d11SubresourceData struct {
	SysMem           unsafe.Pointer
	SysMemPitch      uint32
	SysMemSlicePitch uint32
}

type d3d11SRVDesc struct {
	Format        uint32
	ViewDimension uint32 // 4 = TEXTURE2D
	MostDetailed  uint32
	MipLevels     uint32
	Pad0, Pad1    uint32
}

type d3d11RTVDesc struct {
	Format        uint32
	ViewDimension uint32 // 4 = TEXTURE2D
	MipSlice      uint32
	Pad0, Pad1    uint32
}

type d3d11SamplerDesc struct {
	Filter         uint32
	AddressU       uint32
	AddressV       uint32
	AddressW       uint32
	MipLODBias     float32
	MaxAnisotropy  uint32
	ComparisonFunc uint32
	BorderColor    [4]float32
	MinLOD         float32
	MaxLOD         float32
}

type d3d11Viewport struct {
	TopLeftX float32
	TopLeftY float32
	Width    float32
	Height   float32
	MinDepth float32
	MaxDepth float32
}

func compileHLSL(src, entry, target string) ([]byte, error) {
	if pD3DCompile.Find() != nil {
		return nil, errors.New("d3dcompiler_47.dll not found")
	}
	srcBytes := []byte(src)
	entryBytes := append([]byte(entry), 0)
	targetBytes := append([]byte(target), 0)

	var codeBlob, errBlob unsafe.Pointer
	hr, _, _ := pD3DCompile.Call(
		uintptr(unsafe.Pointer(&srcBytes[0])),
		uintptr(len(srcBytes)),
		0, 0, 0,
		uintptr(unsafe.Pointer(&entryBytes[0])),
		uintptr(unsafe.Pointer(&targetBytes[0])),
		1<<15, // D3DCOMPILE_OPTIMIZATION_LEVEL3
		0,
		uintptr(unsafe.Pointer(&codeBlob)),
		uintptr(unsafe.Pointer(&errBlob)),
	)
	runtime.KeepAlive(srcBytes)
	runtime.KeepAlive(entryBytes)
	runtime.KeepAlive(targetBytes)
	if errBlob != nil {
		defer release(&errBlob)
	}
	if failed(hr) || codeBlob == nil {
		msg := ""
		if errBlob != nil {
			p := comCall(errBlob, 3 /*GetBufferPointer*/)
			n := comCall(errBlob, 4 /*GetBufferSize*/)
			if p != 0 && n > 0 {
				msg = string(unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&p))), n))
			}
		}
		return nil, fmt.Errorf("D3DCompile(%s): %#x %s", entry, uint32(hr), msg)
	}
	defer release(&codeBlob)
	ptr := comCall(codeBlob, 3 /*GetBufferPointer*/)
	sz := comCall(codeBlob, 4 /*GetBufferSize*/)
	return append([]byte(nil), unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&ptr))), sz)...), nil
}

func createLinearSampler(dev unsafe.Pointer) (unsafe.Pointer, error) {
	sd := d3d11SamplerDesc{
		Filter:         0x15, // D3D11_FILTER_MIN_MAG_MIP_LINEAR
		AddressU:       3,    // CLAMP
		AddressV:       3,
		AddressW:       3,
		MaxAnisotropy:  1,
		ComparisonFunc: 1, // NEVER
		MaxLOD:         3.402823466e+38,
	}
	var samp unsafe.Pointer
	if failed(comCall(dev, vtDeviceCreateSamplerState, uintptr(unsafe.Pointer(&sd)), uintptr(unsafe.Pointer(&samp)))) {
		return nil, errors.New("CreateSamplerState failed")
	}
	return samp, nil
}

// ---- Exact HDR SDR-White-Level lookup via QueryDisplayConfig ----

type dcPathSource struct {
	AdapterLow  uint32
	AdapterHigh int32
	ID          uint32
	ModeIdx     uint32
	Flags       uint32
}

type dcPathTarget struct {
	AdapterLow  uint32
	AdapterHigh int32
	ID          uint32
	ModeIdx     uint32
	OutputTech  uint32
	Rotation    uint32
	Scaling     uint32
	RefreshNum  uint32
	RefreshDen  uint32
	ScanLine    uint32
	Available   int32
	Flags       uint32
}

type dcPathInfo struct {
	Source dcPathSource
	Target dcPathTarget
	Flags  uint32
}

type dcModeInfo struct {
	Data [64]byte
}

type dcHeader struct {
	Type        uint32
	Size        uint32
	AdapterLow  uint32
	AdapterHigh int32
	ID          uint32
}

type dcSourceName struct {
	Hdr  dcHeader
	Name [32]uint16
}

type dcSDRWhite struct {
	Hdr   dcHeader
	Level uint32
}

// querySDRWhiteScale returns the linear scRGB value corresponding to SDR white
// (#FFFFFF) on monitor gdiName (e.g. "\\.\DISPLAY1"). Defaults to 1.0 (80 nits).
func querySDRWhiteScale(gdiName string) float32 {
	if pGetDisplayConfigBufferSizes.Find() != nil || pQueryDisplayConfig.Find() != nil || pDisplayConfigGetDeviceInfo.Find() != nil {
		return 1.0
	}
	var numPaths, numModes uint32
	if r, _, _ := pGetDisplayConfigBufferSizes.Call(2 /*QDC_ONLY_ACTIVE_PATHS*/, uintptr(unsafe.Pointer(&numPaths)), uintptr(unsafe.Pointer(&numModes))); r != 0 || numPaths == 0 {
		return 1.0
	}
	paths := make([]dcPathInfo, numPaths)
	modes := make([]dcModeInfo, max(1, numModes))
	if r, _, _ := pQueryDisplayConfig.Call(2, uintptr(unsafe.Pointer(&numPaths)), uintptr(unsafe.Pointer(&paths[0])), uintptr(unsafe.Pointer(&numModes)), uintptr(unsafe.Pointer(&modes[0])), 0); r != 0 {
		return 1.0
	}
	for i := uint32(0); i < numPaths; i++ {
		p := paths[i]
		sn := dcSourceName{Hdr: dcHeader{
			Type:       1, /*GET_SOURCE_NAME*/
			Size:       uint32(unsafe.Sizeof(dcSourceName{})),
			AdapterLow: p.Source.AdapterLow, AdapterHigh: p.Source.AdapterHigh, ID: p.Source.ID,
		}}
		if r, _, _ := pDisplayConfigGetDeviceInfo.Call(uintptr(unsafe.Pointer(&sn))); r != 0 {
			continue
		}
		if syscall.UTF16ToString(sn.Name[:]) != gdiName {
			continue
		}
		wl := dcSDRWhite{Hdr: dcHeader{
			Type:       11, /*GET_SDR_WHITE_LEVEL*/
			Size:       uint32(unsafe.Sizeof(dcSDRWhite{})),
			AdapterLow: p.Target.AdapterLow, AdapterHigh: p.Target.AdapterHigh, ID: p.Target.ID,
		}}
		if r, _, _ := pDisplayConfigGetDeviceInfo.Call(uintptr(unsafe.Pointer(&wl))); r == 0 && wl.Level >= 500 && wl.Level <= 10000 {
			return float32(wl.Level) / 1000.0
		}
	}
	return 1.0
}

// ---- Shader 1: Host Desktop (SDR BGRA8 / 10-bit / HDR scRGB RGBA16F) -> Exact BT.709 NV12 ----

const hlslHostRGBToNV12 = `
cbuffer Params : register(b0) {
    float2 invSize;
    float  invWhite;
    uint   isLinearHDR;
};
Texture2D    srcTex  : register(t0);
SamplerState linSamp : register(s0);

void vs_main(uint id : SV_VertexID, out float4 pos : SV_Position, out float2 uv : TEXCOORD0) {
    uv = float2((id << 1) & 2, id & 2);
    pos = float4(uv * float2(2.0, -2.0) + float2(-1.0, 1.0), 0.0, 1.0);
}

float3 toSRGB(float3 c) {
    if (isLinearHDR == 0) {
        return saturate(c);
    }
    c = max(c * invWhite, 0.0);
    // Preserve exact [0..1] SDR colors; gently roll off HDR specular highlights > 1.0.
    c = c / max(1.0, c);
    float3 lo = c * 12.92;
    float3 hi = 1.055 * pow(max(c, 0.0031308), 1.0 / 2.4) - 0.055;
    return saturate(float3(
        c.r <= 0.0031308 ? lo.r : hi.r,
        c.g <= 0.0031308 ? lo.g : hi.g,
        c.b <= 0.0031308 ? lo.b : hi.b
    ));
}

float ps_y(float4 pos : SV_Position, float2 uv : TEXCOORD0) : SV_Target {
    int2 px = int2(pos.xy);
    float3 rgb = toSRGB(srcTex.Load(int3(px, 0)).rgb);
    float y = 0.2126 * rgb.r + 0.7152 * rgb.g + 0.0722 * rgb.b;
    return (16.0 + 219.0 * y) / 255.0;
}

float2 ps_uv(float4 pos : SV_Position, float2 uv : TEXCOORD0) : SV_Target {
    int2 base = int2(pos.xy) * 2;
    float3 c0 = toSRGB(srcTex.Load(int3(base + int2(0, 0), 0)).rgb);
    float3 c1 = toSRGB(srcTex.Load(int3(base + int2(1, 0), 0)).rgb);
    float3 c2 = toSRGB(srcTex.Load(int3(base + int2(0, 1), 0)).rgb);
    float3 c3 = toSRGB(srcTex.Load(int3(base + int2(1, 1), 0)).rgb);
    float3 rgb = (c0 + c1 + c2 + c3) * 0.25;
    float u = -0.114572 * rgb.r - 0.385428 * rgb.g + 0.5 * rgb.b;
    float v =  0.5 * rgb.r - 0.454153 * rgb.g - 0.045847 * rgb.b;
    return float2((128.0 + 224.0 * u) / 255.0, (128.0 + 224.0 * v) / 255.0);
}
`

type shaderColorParams struct {
	InvW     float32
	InvH     float32
	InvWhite float32
	IsLinear uint32
}

// shaderRGBToNV12 converts any desktop texture (SDR or HDR) to NV12 using exact
// BT.709 math without touching the GPU driver's ID3D11VideoProcessor filters.
// All RTVs and viewports are pre-allocated once to avoid per-frame COM churn.
type shaderRGBToNV12 struct {
	dev     unsafe.Pointer
	ctx     unsafe.Pointer
	vs      unsafe.Pointer
	psY     unsafe.Pointer
	psUV    unsafe.Pointer
	cbuf    unsafe.Pointer
	srcSRV  unsafe.Pointer
	rtvY    []unsafe.Pointer
	rtvUV   []unsafe.Pointer
	vpY     d3d11Viewport
	vpUV    d3d11Viewport
	nullPtr unsafe.Pointer
	w, h    int
}

func newShaderRGBToNV12(dev, ctx, deskTex unsafe.Pointer, nvTexs []unsafe.Pointer, deskFormat uint32, gdiName string, w, h int) (*shaderRGBToNV12, error) {
	s := &shaderRGBToNV12{
		dev:   dev,
		ctx:   ctx,
		w:     w,
		h:     h,
		rtvY:  make([]unsafe.Pointer, len(nvTexs)),
		rtvUV: make([]unsafe.Pointer, len(nvTexs)),
		vpY:   d3d11Viewport{Width: float32(w), Height: float32(h), MaxDepth: 1.0},
		vpUV:  d3d11Viewport{Width: float32(w / 2), Height: float32(h / 2), MaxDepth: 1.0},
	}
	vsCode, err := compileHLSL(hlslHostRGBToNV12, "vs_main", "vs_4_0")
	if err != nil {
		return nil, err
	}
	psYCode, err := compileHLSL(hlslHostRGBToNV12, "ps_y", "ps_4_0")
	if err != nil {
		return nil, err
	}
	psUVCode, err := compileHLSL(hlslHostRGBToNV12, "ps_uv", "ps_4_0")
	if err != nil {
		return nil, err
	}
	if failed(comCall(dev, vtDeviceCreateVertexShader, uintptr(unsafe.Pointer(&vsCode[0])), uintptr(len(vsCode)), 0, uintptr(unsafe.Pointer(&s.vs)))) ||
		failed(comCall(dev, vtDeviceCreatePixelShader, uintptr(unsafe.Pointer(&psYCode[0])), uintptr(len(psYCode)), 0, uintptr(unsafe.Pointer(&s.psY)))) ||
		failed(comCall(dev, vtDeviceCreatePixelShader, uintptr(unsafe.Pointer(&psUVCode[0])), uintptr(len(psUVCode)), 0, uintptr(unsafe.Pointer(&s.psUV)))) {
		s.close()
		return nil, errors.New("create RGB->NV12 shaders failed")
	}
	runtime.KeepAlive(vsCode)
	runtime.KeepAlive(psYCode)
	runtime.KeepAlive(psUVCode)

	srvDesc := d3d11SRVDesc{Format: deskFormat, ViewDimension: 4 /*TEXTURE2D*/, MipLevels: 1}
	if failed(comCall(dev, vtDeviceCreateSRV, uintptr(deskTex), uintptr(unsafe.Pointer(&srvDesc)), uintptr(unsafe.Pointer(&s.srcSRV)))) {
		s.close()
		return nil, errors.New("create desktop SRV failed")
	}
	runtime.KeepAlive(srvDesc)

	yd := d3d11RTVDesc{Format: dxgiFormatR8Unorm, ViewDimension: 4}
	uvd := d3d11RTVDesc{Format: dxgiFormatR8G8Unorm, ViewDimension: 4}
	for i, nvTex := range nvTexs {
		if failed(comCall(dev, vtDeviceCreateRenderTargetView, uintptr(nvTex), uintptr(unsafe.Pointer(&yd)), uintptr(unsafe.Pointer(&s.rtvY[i])))) ||
			failed(comCall(dev, vtDeviceCreateRenderTargetView, uintptr(nvTex), uintptr(unsafe.Pointer(&uvd)), uintptr(unsafe.Pointer(&s.rtvUV[i])))) {
			s.close()
			return nil, errors.New("NV12 R8/R8G8 RTV not supported")
		}
	}
	runtime.KeepAlive(yd)
	runtime.KeepAlive(uvd)

	whiteScale := float32(1.0)
	isLinear := uint32(0)
	if deskFormat == dxgiFormatRGBA16F {
		isLinear = 1
		whiteScale = querySDRWhiteScale(gdiName)
	}
	params := shaderColorParams{
		InvW:     1.0 / float32(w),
		InvH:     1.0 / float32(h),
		InvWhite: 1.0 / whiteScale,
		IsLinear: isLinear,
	}
	bd := d3d11BufferDesc{ByteWidth: 16, Usage: d3d11UsageDefault, BindFlags: d3d11BindConstantBuffer}
	initData := d3d11SubresourceData{SysMem: unsafe.Pointer(&params)}
	if failed(comCall(dev, vtDeviceCreateBuffer, uintptr(unsafe.Pointer(&bd)), uintptr(unsafe.Pointer(&initData)), uintptr(unsafe.Pointer(&s.cbuf)))) {
		s.close()
		return nil, errors.New("create constant buffer failed")
	}
	runtime.KeepAlive(params)
	runtime.KeepAlive(bd)
	runtime.KeepAlive(initData)
	return s, nil
}

func (s *shaderRGBToNV12) convertSlot(slot int) error {
	if slot < 0 || slot >= len(s.rtvY) || s.rtvY[slot] == nil || s.rtvUV[slot] == nil {
		return errors.New("invalid NV12 RTV slot")
	}
	comCall(s.ctx, vtCtxIASetTopology, 4 /*TRIANGLELIST*/)
	comCall(s.ctx, vtCtxVSSetShader, uintptr(s.vs), 0, 0)
	comCall(s.ctx, vtCtxPSSetConstantBufs, 0, 1, uintptr(unsafe.Pointer(&s.cbuf)))
	comCall(s.ctx, vtCtxPSSetSRVs, 0, 1, uintptr(unsafe.Pointer(&s.srcSRV)))

	// Pass 1: Full-resolution Y plane
	comCall(s.ctx, vtCtxRSSetViewports, 1, uintptr(unsafe.Pointer(&s.vpY)))
	comCall(s.ctx, vtCtxOMSetRenderTargets, 1, uintptr(unsafe.Pointer(&s.rtvY[slot])), 0)
	comCall(s.ctx, vtCtxPSSetShader, uintptr(s.psY), 0, 0)
	comCall(s.ctx, vtCtxDraw, 3, 0)

	// Pass 2: Half-resolution UV plane
	comCall(s.ctx, vtCtxRSSetViewports, 1, uintptr(unsafe.Pointer(&s.vpUV)))
	comCall(s.ctx, vtCtxOMSetRenderTargets, 1, uintptr(unsafe.Pointer(&s.rtvUV[slot])), 0)
	comCall(s.ctx, vtCtxPSSetShader, uintptr(s.psUV), 0, 0)
	comCall(s.ctx, vtCtxDraw, 3, 0)

	// Unbind RTV & SRV cleanly so nvTex can be read by the H.264 encoder.
	comCall(s.ctx, vtCtxOMSetRenderTargets, 1, uintptr(unsafe.Pointer(&s.nullPtr)), 0)
	comCall(s.ctx, vtCtxPSSetSRVs, 0, 1, uintptr(unsafe.Pointer(&s.nullPtr)))
	return nil
}

func (s *shaderRGBToNV12) close() {
	for i := range s.rtvY {
		release(&s.rtvY[i])
	}
	for i := range s.rtvUV {
		release(&s.rtvUV[i])
	}
	release(&s.srcSRV)
	release(&s.cbuf)
	release(&s.psUV)
	release(&s.psY)
	release(&s.vs)
}

// ---- Shader 2: Viewer NV12 -> Exact Inverse BT.709 sRGB SwapChain Renderer ----

const hlslViewerNV12ToRGB = `
cbuffer CropParams : register(b0) {
    float2 uvScale; // (visibleW / texW, visibleH / texH) to crop 16-aligned padding
    float2 pad;
};
Texture2D    texY    : register(t0);
Texture2D    texUV   : register(t1);
SamplerState linSamp : register(s0);

void vs_main(uint id : SV_VertexID, out float4 pos : SV_Position, out float2 uv : TEXCOORD0) {
    float2 raw = float2((id << 1) & 2, id & 2);
    uv = raw * uvScale;
    pos = float4(raw * float2(2.0, -2.0) + float2(-1.0, 1.0), 0.0, 1.0);
}

float4 ps_main(float4 pos : SV_Position, float2 uv : TEXCOORD0) : SV_Target {
    float y = (texY.Sample(linSamp, uv).r * 255.0 - 16.0) / 219.0;
    float2 cbcr = (texUV.Sample(linSamp, uv).rg * 255.0 - 128.0) / 224.0;
    float r = y + 1.5748 * cbcr.y;
    float g = y - 0.187324 * cbcr.x - 0.468124 * cbcr.y;
    float b = y + 1.8556 * cbcr.x;
    return float4(saturate(float3(r, g, b)), 1.0);
}
`

type shaderNV12Renderer struct {
	dev   unsafe.Pointer
	ctx   unsafe.Pointer
	vs    unsafe.Pointer
	ps    unsafe.Pointer
	samp  unsafe.Pointer
	cbuf  unsafe.Pointer
	nvTex unsafe.Pointer
	srvY  unsafe.Pointer
	srvUV unsafe.Pointer
	srvs  [2]unsafe.Pointer
	nulls [2]unsafe.Pointer
	vp    d3d11Viewport
	box   d3d11Box
	texW  int
	texH  int
	visW  int
	visH  int
}

func newShaderNV12Renderer(dev, ctx unsafe.Pointer, texW, texH, visW, visH int) (*shaderNV12Renderer, error) {
	r := &shaderNV12Renderer{dev: dev, ctx: ctx, texW: texW, texH: texH, visW: visW, visH: visH}
	vsCode, err := compileHLSL(hlslViewerNV12ToRGB, "vs_main", "vs_4_0")
	if err != nil {
		return nil, err
	}
	psCode, err := compileHLSL(hlslViewerNV12ToRGB, "ps_main", "ps_4_0")
	if err != nil {
		return nil, err
	}
	if failed(comCall(dev, vtDeviceCreateVertexShader, uintptr(unsafe.Pointer(&vsCode[0])), uintptr(len(vsCode)), 0, uintptr(unsafe.Pointer(&r.vs)))) ||
		failed(comCall(dev, vtDeviceCreatePixelShader, uintptr(unsafe.Pointer(&psCode[0])), uintptr(len(psCode)), 0, uintptr(unsafe.Pointer(&r.ps)))) {
		r.close()
		return nil, errors.New("create NV12->RGB shaders failed")
	}
	if r.samp, err = createLinearSampler(dev); err != nil {
		r.close()
		return nil, err
	}

	// Dedicated shader-readable NV12 texture receiving raw DMA copies from decoder output.
	td := d3d11Texture2DDesc{
		Width: uint32(texW), Height: uint32(texH), MipLevels: 1, ArraySize: 1,
		Format: dxgiFormatNV12, SampleCount: 1, Usage: d3d11UsageDefault,
		BindFlags: d3d11BindShaderResource,
	}
	if failed(comCall(dev, vtDeviceCreateTexture2D, uintptr(unsafe.Pointer(&td)), 0, uintptr(unsafe.Pointer(&r.nvTex)))) {
		r.close()
		return nil, errors.New("create shader NV12 texture failed")
	}
	yd := d3d11SRVDesc{Format: dxgiFormatR8Unorm, ViewDimension: 4, MipLevels: 1}
	uvd := d3d11SRVDesc{Format: dxgiFormatR8G8Unorm, ViewDimension: 4, MipLevels: 1}
	if failed(comCall(dev, vtDeviceCreateSRV, uintptr(r.nvTex), uintptr(unsafe.Pointer(&yd)), uintptr(unsafe.Pointer(&r.srvY)))) ||
		failed(comCall(dev, vtDeviceCreateSRV, uintptr(r.nvTex), uintptr(unsafe.Pointer(&uvd)), uintptr(unsafe.Pointer(&r.srvUV)))) {
		r.close()
		return nil, errors.New("create NV12 SRVs failed")
	}
	r.srvs = [2]unsafe.Pointer{r.srvY, r.srvUV}
	runtime.KeepAlive(yd)
	runtime.KeepAlive(uvd)

	crop := [4]float32{float32(visW) / float32(texW), float32(visH) / float32(texH), 0, 0}
	bd := d3d11BufferDesc{ByteWidth: 16, Usage: d3d11UsageDefault, BindFlags: d3d11BindConstantBuffer}
	initData := d3d11SubresourceData{SysMem: unsafe.Pointer(&crop[0])}
	if failed(comCall(dev, vtDeviceCreateBuffer, uintptr(unsafe.Pointer(&bd)), uintptr(unsafe.Pointer(&initData)), uintptr(unsafe.Pointer(&r.cbuf)))) {
		r.close()
		return nil, errors.New("create crop constant buffer failed")
	}
	runtime.KeepAlive(crop)
	runtime.KeepAlive(bd)
	runtime.KeepAlive(initData)
	return r, nil
}

type d3d11Box struct {
	Left, Top, Front, Right, Bottom, Back uint32
}

// copyFromDecoder copies raw decoded NV12 bytes from decoder surface[subSlice] with zero alteration.
func (r *shaderNV12Renderer) copyFromDecoder(decTex unsafe.Pointer, subSlice uint32) {
	var td d3d11Texture2DDesc
	comCall(decTex, 10 /*ID3D11Texture2D::GetDesc*/, uintptr(unsafe.Pointer(&td)))
	if int(td.Width) == r.texW && int(td.Height) == r.texH {
		comCall(r.ctx, vtCtxCopySubresourceRegion, uintptr(r.nvTex), 0, 0, 0, 0, uintptr(decTex), uintptr(subSlice), 0)
		return
	}
	w := min(r.texW, int(td.Width)) &^ 1
	h := min(r.texH, int(td.Height)) &^ 1
	if w > 0 && h > 0 {
		r.box = d3d11Box{Right: uint32(w), Bottom: uint32(h), Back: 1}
		comCall(r.ctx, vtCtxCopySubresourceRegion, uintptr(r.nvTex), 0, 0, 0, 0, uintptr(decTex), uintptr(subSlice), uintptr(unsafe.Pointer(&r.box)))
	}
}

// draw renders the NV12 texture directly onto rtv at viewport (dx, dy, dw, dh).
func (r *shaderNV12Renderer) draw(rtv unsafe.Pointer, dx, dy, dw, dh int) {
	r.vp = d3d11Viewport{TopLeftX: float32(dx), TopLeftY: float32(dy), Width: float32(dw), Height: float32(dh), MaxDepth: 1.0}
	comCall(r.ctx, vtCtxRSSetViewports, 1, uintptr(unsafe.Pointer(&r.vp)))
	comCall(r.ctx, vtCtxOMSetRenderTargets, 1, uintptr(unsafe.Pointer(&rtv)), 0)
	comCall(r.ctx, vtCtxIASetTopology, 4 /*TRIANGLELIST*/)
	comCall(r.ctx, vtCtxVSSetShader, uintptr(r.vs), 0, 0)
	comCall(r.ctx, vtCtxVSSetConstantBufs, 0, 1, uintptr(unsafe.Pointer(&r.cbuf)))
	comCall(r.ctx, vtCtxPSSetShader, uintptr(r.ps), 0, 0)
	comCall(r.ctx, vtCtxPSSetConstantBufs, 0, 1, uintptr(unsafe.Pointer(&r.cbuf)))
	comCall(r.ctx, vtCtxPSSetSamplers, 0, 1, uintptr(unsafe.Pointer(&r.samp)))
	comCall(r.ctx, vtCtxPSSetSRVs, 0, 2, uintptr(unsafe.Pointer(&r.srvs[0])))
	comCall(r.ctx, vtCtxDraw, 3, 0)

	comCall(r.ctx, vtCtxPSSetSRVs, 0, 2, uintptr(unsafe.Pointer(&r.nulls[0])))
	runtime.KeepAlive(rtv)
}

func (r *shaderNV12Renderer) close() {
	release(&r.srvUV)
	release(&r.srvY)
	release(&r.nvTex)
	release(&r.cbuf)
	release(&r.samp)
	release(&r.ps)
	release(&r.vs)
}
