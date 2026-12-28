#ifndef CEF_SHIM_LINK_REFERRER_H
#define CEF_SHIM_LINK_REFERRER_H

/* shim_link_referrer.c. IO thread: the main frame's document came with this response. */
void shim_link_policy_note(int browser_id, cef_request_t* request, cef_response_t* response);
/* UI thread: the main frame shows that document now. */
void shim_link_policy_page(cef_browser_t* browser, cef_frame_t* frame);
/* UI thread: the main frame's address is url now, by a new document or the one it had. */
void shim_link_policy_moved(cef_browser_t* browser, const cef_string_t* url);
/* UI thread: url is a link on this frame's page. A number for load, 0 when no referrer goes with it. */
int shim_link_referrer_note(cef_browser_t* browser, cef_frame_t* frame, const cef_string_t* url);
/* UI thread: this browser loads that link now, with its referrer. 0 when it does not. */
int shim_link_referrer_load(cef_browser_t* browser, const cef_string_t* url, int ticket);

#endif
