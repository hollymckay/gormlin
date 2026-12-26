#ifndef GORMLIN_COMPUTER_USE_PERMISSIONS_MAC_H
#define GORMLIN_COMPUTER_USE_PERMISSIONS_MAC_H

// One bit per row of the permissions window, in row order.
#define CU_PERM_SCREEN_RECORDING 1
#define CU_PERM_ACCESSIBILITY 2
#define CU_PERM_INPUT_MONITORING 4
#define CU_PERM_ALL 7

// The permissions this process holds now. macOS answers a long-running process from what it
// held at its start, so Gormlin asks from a fresh child (--computer-use-permissions). With
// list_screen_recording it also makes macOS list the app there, which can show macOS's own prompt.
int cu_mac_permissions(int list_screen_recording);

// The bundle identifier macOS files this app's permissions under, for the caller to free;
// NULL when the process does not run from an app bundle.
char *cu_mac_bundle_identifier(void);

// Gormlin's own permissions window: one row per permission with its state and a button that
// opens that list in System Settings. All three calls may come from any thread.
void cu_mac_permission_window_show(int granted);
void cu_mac_permission_window_update(int granted);
void cu_mac_permission_window_close(void);
int cu_mac_permission_window_open(void);
// Whether the person put the window away, and whether they opened the Screen Recording list from it.
int cu_mac_permission_later(void);
int cu_mac_permission_screen_asked(void);

#endif
