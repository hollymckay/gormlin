//go:build darwin

#import <AppKit/AppKit.h>
#include "shim_presentation_mac.h"

/* NSApplication's existing sendEvent boundary calls this before menu/paste
 * dispatch. CEF host-injected events go directly to the render widget and
 * never pass through NSApplication. No global tap. The one synthesized
 * NSEvent is the agent wheel (shim_content_wheel_darwin.m, the project lead's Option A,
 * 2026-10-21): never posted, handed straight to Chromium's widget view. */
static int filtering_enabled;
void shim_mac_content_input_install(void) { filtering_enabled = 1; }
void shim_mac_content_input_remove(void) { filtering_enabled = 0; }

int shim_mac_content_input_ready(int handle) {
  shim_mac_content_t* r = shim_mac_content_get(handle);
  if (!r || r->closing || !r->page || !r->container) return 0;
  return filtering_enabled &&
      [(NSView*)r->page isDescendantOf:(NSView*)r->container];
}

int shim_mac_content_set_owner(int handle, const unsigned short* label, int len) {
  shim_mac_content_t* r = shim_mac_content_get(handle);
  if (!r || r->closing || len < 0 || (len && !label)) return 0;
  unsigned short* copy = len ? malloc((size_t)len * sizeof(*copy)) : NULL;
  if (copy) memcpy(copy, label, (size_t)len * sizeof(*copy));
  free(r->label); r->label = copy; r->label_len = copy ? len : 0;
  r->owner_active = len > 0;
  shim_mac_content_input_install();
  if (len && !copy)
    goCefMacContentNote(SHIM_MAC_NOTE_CURSOR_LABEL, handle, r->browser_id,
        (unsigned long long)r->geometry_revision, (char*)"allocation");
  if (!r->owner_active) shim_mac_cursor_remove(r);
  shim_mac_content_refresh(r);
  return shim_mac_content_input_ready(handle);
}

void shim_mac_content_target(int handle, int x, int y) {
  shim_mac_content_t* r = shim_mac_content_get(handle);
  if (!r || !r->owner_active || r->closing) return;
  r->target_x = x; r->target_y = y;
  if (!shim_mac_cursor_present(r)) {
    goCefMacContentNote(SHIM_MAC_NOTE_CURSOR_TARGET, handle, r->browser_id,
        (unsigned long long)r->geometry_revision, (char*)r->failure);
    shim_mac_content_retry(r);
  }
}
