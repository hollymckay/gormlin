#ifndef CEF_SHIM_LINK_REFERRER_H
#define CEF_SHIM_LINK_REFERRER_H

/* shim_link_referrer.c. IO thread: the main frame's document came with this response. */
void shim_link_policy_note(int browser_id, cef_request_t* request, cef_response_t* response);
/* UI thread: url is a link on this frame's page. A number for bind, 0 when no referrer goes with it. */
int shim_link_referrer_note(cef_browser_t* browser, cef_frame_t* frame, const cef_string_t* url);
/* UI thread: this browser loads that link next. */
void shim_link_referrer_bind(int ticket, int browser_id);
/* IO thread, before the main frame's request goes out. */
void shim_link_referrer_apply(int browser_id, cef_request_t* request);

#endif
