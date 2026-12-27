//go:build windows && cgo

#include "wgc_private.h"
#include <tlhelp32.h>

static wgc_rect rect(RECT r) {wgc_rect v={r.left,r.top,r.right,r.bottom};return v;}
static int parent_matches(DWORD expected) {
 HANDLE snapshot=CreateToolhelp32Snapshot(TH32CS_SNAPPROCESS,0);
 if(snapshot==INVALID_HANDLE_VALUE) return 0;
 PROCESSENTRY32W entry={0};entry.dwSize=sizeof(entry);
 int found=0;
 if(Process32FirstW(snapshot,&entry)) do {
  if(entry.th32ProcessID==GetCurrentProcessId()) {found=entry.th32ParentProcessID==expected;break;}
 } while(Process32NextW(snapshot,&entry));
 CloseHandle(snapshot);
 return found;
}
int wgc_geometry_read(wgc_state* s,wgc_geometry* g) {
 memset(g,0,sizeof(*g));
 DWORD child_pid=0,shell_pid=0;
 if(!IsWindow(s->child) || !parent_matches(s->pid)) return wgc_fail(s,"target_identity",E_ACCESSDENIED);
 HWND shell=GetAncestor(s->child,GA_ROOT);
 /* Browser content is a child HWND. The CEF-owned shell is itself a top-level
  * HWND, so its capture target and root are the same window. Both are valid
  * after the exact owner and parent-process checks below. */
 if(!shell || (s->shell && s->shell!=shell)) return wgc_fail(s,"target_topology",E_INVALIDARG);
 /* A lent page that went back to the shell is never read there. */
 if(s->stage && shell!=s->stage) return wgc_fail(s,"target_left_stage",HRESULT_FROM_WIN32(ERROR_RETRY));
 GetWindowThreadProcessId(s->child,&child_pid);GetWindowThreadProcessId(shell,&shell_pid);
 if(child_pid!=s->pid || shell_pid!=s->pid) return wgc_fail(s,"target_process",E_ACCESSDENIED);
 if(!IsWindowVisible(s->child) || !IsWindowVisible(shell) || IsIconic(shell)) return wgc_fail(s,"target_not_visible",HRESULT_FROM_WIN32(ERROR_NOT_READY));
 DWORD cloaked=0;
 HRESULT hr=DwmGetWindowAttribute(shell,DWMWA_CLOAKED,&cloaked,sizeof(cloaked));
 if(FAILED(hr)) return wgc_fail(s,"target_cloak_query",hr);
 if(cloaked && !s->stage) return wgc_fail(s,"target_cloaked",HRESULT_FROM_WIN32(ERROR_NOT_READY));
 RECT client,window,frame;
 if(!GetClientRect(s->child,&client) || !GetWindowRect(shell,&window)) return wgc_fail(s,"target_geometry",HRESULT_FROM_WIN32(GetLastError()));
 POINT points[2]={{client.left,client.top},{client.right,client.bottom}};
 if(!ClientToScreen(s->child,&points[0]) || !ClientToScreen(s->child,&points[1])) return wgc_fail(s,"target_client_origin",HRESULT_FROM_WIN32(GetLastError()));
 client=(RECT){points[0].x,points[0].y,points[1].x,points[1].y};
 hr=DwmGetWindowAttribute(shell,DWMWA_EXTENDED_FRAME_BOUNDS,&frame,sizeof(frame));
 if(FAILED(hr)) return wgc_fail(s,"target_frame_bounds",hr);
 int w=client.right-client.left,h=client.bottom-client.top;
 if(w<=0 || h<=0 || w>WGC_MAX_DIMENSION || h>WGC_MAX_DIMENSION || (uint64_t)w*h>WGC_MAX_PIXELS) return wgc_fail(s,"target_size_limit",E_INVALIDARG);
 typedef UINT (WINAPI *get_dpi_fn)(HWND);
 get_dpi_fn get_dpi=(get_dpi_fn)GetProcAddress(GetModuleHandleW(L"user32.dll"),"GetDpiForWindow");
 if(!get_dpi || !(g->dpi=get_dpi(s->child))) return wgc_fail(s,"target_dpi",E_FAIL);
 g->child=rect(client);g->window=rect(window);g->dwm=rect(frame);s->shell=shell;
 return 1;
}
int wgc_geometry_align(wgc_state* s,wgc_geometry* g,int width,int height) {
 if(width<=0 || height<=0 || width>WGC_MAX_DIMENSION || height>WGC_MAX_DIMENSION || (uint64_t)width*height>WGC_MAX_PIXELS) return wgc_fail(s,"frame_size_limit",E_INVALIDARG);
 if(g->dwm.right-g->dwm.left==width && g->dwm.bottom-g->dwm.top==height) {g->frame=g->dwm;g->frame_kind=1;}
 else if(g->window.right-g->window.left==width && g->window.bottom-g->window.top==height) {g->frame=g->window;g->frame_kind=2;}
 else return wgc_fail(s,"frame_origin_unresolved",HRESULT_FROM_WIN32(ERROR_RETRY));
 g->crop=(wgc_rect){g->child.left-g->frame.left,g->child.top-g->frame.top,g->child.right-g->frame.left,g->child.bottom-g->frame.top};
 /* The shell captured as its own target (harness_screenshot) has no system
  * border, so its client area is its whole window. Maximized, Windows places
  * that window 8 px past each screen edge (x=-8 y=-8) while the frame holds
  * only the visible part, so the crop is clipped to the frame and the image is
  * the visible window (2026-11-09: three maximized captures failed here). A
  * browser child keeps the strict check: its image must match its page for
  * input coordinates. */
 if(s->child==s->shell) {
  if(g->crop.left<0) g->crop.left=0;
  if(g->crop.top<0) g->crop.top=0;
  if(g->crop.right>width) g->crop.right=width;
  if(g->crop.bottom>height) g->crop.bottom=height;
 }
 if(g->crop.left<0 || g->crop.top<0 || g->crop.right>width || g->crop.bottom>height || g->crop.right<=g->crop.left || g->crop.bottom<=g->crop.top) return wgc_fail(s,"crop_outside_frame",E_INVALIDARG);
 return 1;
}
