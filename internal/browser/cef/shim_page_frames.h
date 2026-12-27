#ifndef CEF_SHIM_PAGE_FRAMES_H
#define CEF_SHIM_PAGE_FRAMES_H

/* Asks handle's page to say when it has drawn three animation frames
 * (shim_page_frames_render.c); goCefPageFrames then names request. 0 when the
 * page cannot be asked. A page without a script context never answers. */
int shim_page_frames_request(int handle, const unsigned short* request, int length);

#ifdef CEF_SHIM_INTERNAL_H
int shim_page_frames_browser_message(cef_browser_t* browser, cef_process_id_t source,
    cef_process_message_t* message);
int shim_page_frames_render_message(cef_browser_t* browser, cef_frame_t* frame,
    cef_process_id_t source, cef_process_message_t* message);
#endif

#endif
