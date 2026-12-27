//go:build windows && cgo

#include <initguid.h>
#include "wgc_private.h"

int wgc_fail(wgc_state* s,const char* stage,HRESULT hr) {
 strncpy(s->out->stage,stage,sizeof(s->out->stage)-1);
 s->out->hr=(int32_t)hr;
 return 0;
}
void wgc_release(void* p) { if(p) IUnknown_Release((IUnknown*)p); }
void wgc_close(void* p) {
 IClosable* closer=NULL;
 if(p && SUCCEEDED(IUnknown_QueryInterface((IUnknown*)p,&IID_IClosable,(void**)&closer))) {
  IClosable_Close(closer);
  wgc_release(closer);
 }
}
HRESULT wgc_factory(const wchar_t* name,REFIID iid,void** result) {
 HSTRING str=NULL;
 HRESULT hr=WindowsCreateString(name,(UINT32)wcslen(name),&str);
 if(SUCCEEDED(hr)) hr=RoGetActivationFactory(str,iid,result);
 if(str) WindowsDeleteString(str);
 return hr;
}
int wgc_deadline(wgc_state* s) {
 if(GetTickCount64()>=s->deadline) return wgc_fail(s,"native_deadline",HRESULT_FROM_WIN32(WAIT_TIMEOUT));
 return 1;
}
void wgc_free(wgc_result* out) { if(out) {free(out->pixels);out->pixels=NULL;} }

int wgc_capture(uint64_t child,uint64_t stage,uint32_t owner_pid,wgc_result* out) {
 if(!out) return 0;
 memset(out,0,sizeof(*out));
 wgc_state s={0};s.out=out;s.child=(HWND)(ULONG_PTR)child;s.stage=(HWND)(ULONG_PTR)stage;s.pid=owner_pid;
 s.deadline=GetTickCount64()+5500;
 out->child=child;out->owner_pid=owner_pid;
 typedef HANDLE (WINAPI *dpi_context_fn)(HANDLE);
 dpi_context_fn set_dpi=(dpi_context_fn)GetProcAddress(GetModuleHandleW(L"user32.dll"),"SetThreadDpiAwarenessContext");
 if(!set_dpi) return wgc_fail(&s,"dpi_awareness_api",E_NOTIMPL);
 HANDLE prior=set_dpi((HANDLE)(LONG_PTR)-4); /* PER_MONITOR_AWARE_V2 */
 if(!prior) return wgc_fail(&s,"dpi_awareness",HRESULT_FROM_WIN32(GetLastError()));
 HRESULT hr=RoInitialize(RO_INIT_MULTITHREADED);
 int initialized=SUCCEEDED(hr),ok=0;
 if(!initialized) { wgc_fail(&s,"winrt_initialize",hr);goto cleanup; }
 if(!wgc_geometry_read(&s,&out->before) || !wgc_deadline(&s)) goto cleanup;
 out->shell=(uint64_t)(ULONG_PTR)s.shell;
 if(!wgc_setup(&s) || !wgc_deadline(&s)) goto cleanup;
 if(!wgc_frame_read(&s)) goto cleanup;
 if(!wgc_geometry_read(&s,&out->after)) goto cleanup;
 if(!wgc_geometry_align(&s,&out->after,s.size.Width,s.size.Height)) goto cleanup;
 if(memcmp(&out->before,&out->after,sizeof(out->before))!=0) {
  wgc_fail(&s,"geometry_changed",HRESULT_FROM_WIN32(ERROR_RETRY));goto cleanup;
 }
 ok=wgc_deadline(&s);
cleanup:
 wgc_release(s.staging);
 wgc_close(s.frame);wgc_release(s.frame);
 wgc_close(s.session);wgc_release(s.session);
 wgc_close(s.pool);wgc_release(s.pool);
 wgc_release(s.item);
 wgc_close(s.winrt_device);wgc_release(s.winrt_device);
 wgc_release(s.context);wgc_release(s.device);
 if(initialized) RoUninitialize();
 set_dpi(prior);
 if(!ok) wgc_free(out);
 return ok;
}
