#ifndef GORMLIN_WGC_PRIVATE_H
#define GORMLIN_WGC_PRIVATE_H
#define COBJMACROS
#define WIDL_using_Windows_Graphics_Capture
#define WIDL_using_Windows_Graphics_DirectX_Direct3D11
#define WIDL_using_Windows_Graphics_DirectX
#define WIDL_using_Windows_Graphics
#define WIDL_using_Windows_Foundation
#include <windows.h>
#include <roapi.h>
#include <winstring.h>
#include <d3d11.h>
#include <dxgi.h>
#include <dwmapi.h>
#include <windows.graphics.capture.h>
#include <windows.graphics.capture.interop.h>
#include <windows.graphics.directx.direct3d11.h>
#include <stdlib.h>
#include <string.h>
#include "wgc.h"
#define WGC_MAX_PIXELS (16ULL*1024*1024)
#define WGC_MAX_DIMENSION 8192

/* SDK windows.graphics.directx.direct3d11.interop.h contract, expressed as C.
 * MinGW ships the underlying WinRT interfaces and D3D11 export, not this shim. */
HRESULT WINAPI CreateDirect3D11DeviceFromDXGIDevice(IDXGIDevice*,IInspectable**);
typedef struct wgc_dxgi_access wgc_dxgi_access;
typedef struct {
 HRESULT (STDMETHODCALLTYPE *QueryInterface)(wgc_dxgi_access*,REFIID,void**);
 ULONG (STDMETHODCALLTYPE *AddRef)(wgc_dxgi_access*);
 ULONG (STDMETHODCALLTYPE *Release)(wgc_dxgi_access*);
 HRESULT (STDMETHODCALLTYPE *GetInterface)(wgc_dxgi_access*,REFIID,void**);
} wgc_dxgi_access_vtbl;
struct wgc_dxgi_access { const wgc_dxgi_access_vtbl* lpVtbl; };
static const GUID wgc_iid_dxgi_access={0xa9b3d012,0x3df2,0x4ee3,{0xb8,0xd1,0x86,0x95,0xf4,0x57,0xd3,0xc1}};

typedef struct {
 wgc_result* out;
 HWND child,shell,stage;
 DWORD pid;
 ULONGLONG deadline;
 ID3D11Device* device;
 ID3D11DeviceContext* context;
 IDirect3DDevice* winrt_device;
 IGraphicsCaptureItem* item;
 IDirect3D11CaptureFramePool* pool;
 IGraphicsCaptureSession* session;
 IDirect3D11CaptureFrame* frame;
 ID3D11Texture2D* staging;
 SizeInt32 size;
} wgc_state;
int wgc_fail(wgc_state*,const char*,HRESULT);
HRESULT wgc_factory(const wchar_t*,REFIID,void**);
void wgc_release(void*);
void wgc_close(void*);
int wgc_deadline(wgc_state*);
int wgc_geometry_read(wgc_state*,wgc_geometry*);
int wgc_geometry_align(wgc_state*,wgc_geometry*,int,int);
int wgc_setup(wgc_state*);
int wgc_frame_read(wgc_state*);
#endif
