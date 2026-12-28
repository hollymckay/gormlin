//go:build windows || linux

#include "shim_views_private.h"
#include "include/capi/cef_image_capi.h"

typedef cef_image_t* (*create_image_t)(void);

static unsigned int little32(const unsigned char* bytes) {
  return (unsigned int)bytes[0] | ((unsigned int)bytes[1] << 8) |
         ((unsigned int)bytes[2] << 16) | ((unsigned int)bytes[3] << 24);
}

/* The checked-in ICO contains PNG entries. Keep one source asset for the exe
 * resource and the CEF-owned Views window; never depend on the cwd at run time. */
static int png_entry(const unsigned char* ico, size_t length, int pixels,
                     const unsigned char** png, size_t* png_len) {
  static const unsigned char signature[8] = {
      0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'};
  unsigned int count, i;
  if (ico == NULL || length < 6 || ico[0] != 0 || ico[1] != 0 ||
      ico[2] != 1 || ico[3] != 0) return 0;
  count = (unsigned int)ico[4] | ((unsigned int)ico[5] << 8);
  if (count > (length - 6) / 16) return 0;
  for (i = 0; i < count; i++) {
    const unsigned char* entry = ico + 6 + i * 16;
    unsigned int width = entry[0] == 0 ? 256 : entry[0];
    unsigned int height = entry[1] == 0 ? 256 : entry[1];
    unsigned int size = little32(entry + 8);
    unsigned int offset = little32(entry + 12);
    if (width != (unsigned int)pixels || height != width) continue;
    if (offset > length || size > length - offset || size < 8 ||
        memcmp(ico + offset, signature, sizeof(signature)) != 0) return 0;
    *png = ico + offset;
    *png_len = size;
    return 1;
  }
  return 0;
}

static cef_image_t* icon_image(create_image_t create, const unsigned char* ico,
                                size_t length, int base_size) {
  const unsigned char *one, *two;
  size_t one_len, two_len;
  cef_image_t* image;
  if (!png_entry(ico, length, base_size, &one, &one_len) ||
      !png_entry(ico, length, base_size * 2, &two, &two_len)) return NULL;
  image = create();
  if (image == NULL) return NULL;
  if (!image->add_png(image, 1.0f, one, one_len) ||
      !image->add_png(image, 2.0f, two, two_len)) {
    image->base.release(&image->base);
    return NULL;
  }
  return image;
}

static create_image_t image_create(void) {
#if defined(_WIN32)
  HMODULE cefdll = GetModuleHandleW(L"libcef.dll");
  return cefdll ? (create_image_t)(void*)GetProcAddress(cefdll, "cef_image_create") : NULL;
#else
  return p_cef_image_create;
#endif
}

int shim_views_apply_icons(cef_window_t* window, const unsigned char* ico,
                           size_t length) {
  create_image_t create = image_create();
  cef_image_t *small, *large;
  if (window == NULL || create == NULL || window->set_window_icon == NULL ||
      window->set_window_app_icon == NULL) return 0;
  small = icon_image(create, ico, length, 16);
  large = icon_image(create, ico, length, 64);
  if (small == NULL || large == NULL) {
    if (small != NULL) small->base.release(&small->base);
    if (large != NULL) large->base.release(&large->base);
    return 0;
  }
  window->set_window_icon(window, small);
  window->set_window_app_icon(window, large);
  /* The Views setters consume the C API image references. Releasing either
   * pointer here dereferences an image already owned by the window. */
  return 1;
}
