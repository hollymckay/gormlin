#ifndef CEF_SHIM_LINK_REFERRER_H
#define CEF_SHIM_LINK_REFERRER_H

/* IO thread: a navigation's request and response. */
void shim_link_request(int id, cef_request_t* request);
void shim_link_policy_note(int id, cef_frame_t* frame, cef_request_t* request, cef_response_t* response);
/* UI thread: the document committed, its frame went away, or the browser closed. */
void shim_link_policy_page(cef_browser_t* browser, cef_frame_t* frame, cef_transition_type_t transition);
void shim_link_frame_gone(cef_frame_t* frame);
void shim_link_forget(int id);
/* UI thread: url is a link on this frame's page. A number for load, 0 when no referrer goes with it. */
int shim_link_referrer_note(cef_browser_t* browser, cef_frame_t* frame, const cef_string_t* url);
/* UI thread: this browser loads that link now, with its referrer. 0 when it does not. */
int shim_link_referrer_load(cef_browser_t* browser, const cef_string_t* url, int ticket);

#endif
