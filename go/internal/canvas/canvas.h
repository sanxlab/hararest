#include <cairo.h>
#include <pango/pangocairo.h>

typedef struct { double r, g, b, a; } color;
typedef struct { color color; int blur; double x, y; } shadow;
typedef struct { double width, ink_ascent, ink_descent, ascent, descent; } text_size;

void canvas_arc_to(cairo_t *cr, double x1, double y1, double x2, double y2, double radius);
void canvas_quad_to(cairo_t *cr, double x1, double y1, double x2, double y2);
void canvas_draw(cairo_t *cr, cairo_surface_t *source, double sx, double sy, double sw, double sh,
	double dx, double dy, double dw, double dh, double alpha, const shadow *shade);
void canvas_resize(cairo_surface_t *to, cairo_surface_t *from, double ratio);

PangoLayout *canvas_layout(cairo_t *cr);
void canvas_font(PangoLayout *layout, const char *family, int weight, int italic, double size);
text_size canvas_measure(cairo_t *cr, PangoLayout *layout, const char *text, int length);
void canvas_text_path(cairo_t *cr, PangoLayout *layout, const char *text, int length, double x, double y, int align, int middle);
void canvas_show(cairo_t *cr, PangoLayout *layout, const char *text, int length, double x, double y, double size);
