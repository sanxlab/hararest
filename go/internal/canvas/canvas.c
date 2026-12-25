// These functions follow node-canvas 3.2 (MIT, © Automattic, LearnBoost and
// contributors), so pictures look the same as those of the Node version.
#include "canvas.h"

#include <math.h>
#include <stdint.h>
#include <stdlib.h>

void canvas_arc_to(cairo_t *cr, double x1, double y1, double x2, double y2, double radius) {
	double x0, y0;
	cairo_get_current_point(cr, &x0, &y0);
	double ax = x0 - x1, ay = y0 - y1, bx = x2 - x1, by = y2 - y1;
	double a = hypot(ax, ay), b = hypot(bx, by);
	double cosine = (ax * bx + ay * by) / (a * b);
	if (a == 0 || b == 0 || radius == 0 || cosine <= -1 || cosine >= 1) {
		cairo_line_to(cr, x1, y1);
		return;
	}
	// The circle touches both lines at this distance from the corner.
	double distance = radius / tan(acos(cosine) / 2);
	double startx = x1 + ax * distance / a, starty = y1 + ay * distance / a;
	double endx = x1 + bx * distance / b, endy = y1 + by * distance / b;
	double normalx = ay / a, normaly = -ax / a;
	if (normalx * bx + normaly * by < 0) normalx = -normalx, normaly = -normaly;
	double cx = startx + radius * normalx, cy = starty + radius * normaly;
	double from = atan2(starty - cy, startx - cx), to = atan2(endy - cy, endx - cx);
	cairo_line_to(cr, startx, starty);
	if (ax * by - ay * bx > 0) cairo_arc_negative(cr, cx, cy, radius, from, to);
	else cairo_arc(cr, cx, cy, radius, from, to);
}

void canvas_quad_to(cairo_t *cr, double x1, double y1, double x2, double y2) {
	double x0, y0;
	cairo_get_current_point(cr, &x0, &y0);
	cairo_curve_to(cr, x0 + 2.0 / 3 * (x1 - x0), y0 + 2.0 / 3 * (y1 - y0), x2 + 2.0 / 3 * (x1 - x2), y2 + 2.0 / 3 * (y1 - y2), x2, y2);
}

// blur averages every pixel with its neighbours three times, which comes close
// to a Gaussian blur. Sums over rectangles make it independent of the radius.
static void blur(cairo_surface_t *surface, int blur) {
	int radius = blur * 0.57735f + 0.5f;
	int width = cairo_image_surface_get_width(surface), height = cairo_image_surface_get_height(surface);
	if (radius < 1 || width <= 2 * radius || height <= 2 * radius) return;
	uint32_t *sums = malloc((size_t)width * height * sizeof *sums);
	if (!sums) return;
	cairo_surface_flush(surface);
	unsigned char *data = cairo_image_surface_get_data(surface);
	double scale = 1.0 / (4 * radius * radius);
	for (int pass = 0; pass < 3; pass++) {
		for (int channel = 0; channel < 4; channel++) {
			unsigned char *pixel = data + channel;
			uint32_t *sum = sums;
			for (int y = 0; y < height; y++) {
				uint32_t row = 0;
				for (int x = 0; x < width; x++, pixel += 4, sum++) {
					row += *pixel;
					*sum = row + (y > 0 ? sum[-width] : 0);
				}
			}
			for (int y = radius; y < height - radius; y++) {
				uint32_t *top = sums + (size_t)(y - radius) * width, *bottom = sums + (size_t)(y + radius) * width;
				pixel = data + ((size_t)y * width + radius) * 4 + channel;
				for (int x = 0; x < width - 2 * radius; x++, pixel += 4) {
					*pixel = (bottom[x + 2 * radius] + top[x] - bottom[x] - top[x + 2 * radius]) * scale;
				}
			}
		}
	}
	cairo_surface_mark_dirty(surface);
	free(sums);
}

void canvas_draw(cairo_t *cr, cairo_surface_t *source, double sx, double sy, double sw, double sh,
	double dx, double dy, double dw, double dh, double alpha, const shadow *shade) {
	int width = cairo_image_surface_get_width(source), height = cairo_image_surface_get_height(source);
	if (sw == 0 || sh == 0 || dw == 0 || dh == 0) return;
	cairo_surface_t *scaled = NULL;
	if (sx != 0 || sy != 0 || sw != width || sh != height || dw != sw || dh != sh) {
		double fx = dw / sw, fy = dh / sh;
		double visiblew = fmin(sw, width - sx), visibleh = fmin(sh, height - sy);
		scaled = cairo_image_surface_create(CAIRO_FORMAT_ARGB32, round(visiblew * fx), round(visibleh * fy));
		cairo_t *copy = cairo_create(scaled);
		cairo_scale(copy, fx, fy);
		cairo_set_source_surface(copy, source, -sx, -sy);
		cairo_pattern_set_filter(cairo_get_source(copy), CAIRO_FILTER_GOOD);
		cairo_pattern_set_extend(cairo_get_source(copy), CAIRO_EXTEND_REFLECT); // Keeps the edges opaque.
		cairo_paint(copy);
		cairo_destroy(copy);
		source = scaled;
	}
	if (shade) {
		int pad = shade->blur * 2;
		cairo_surface_t *dark = cairo_image_surface_create(CAIRO_FORMAT_ARGB32, dw + 2 * pad, dh + 2 * pad);
		cairo_t *copy = cairo_create(dark);
		cairo_set_source_rgba(copy, shade->color.r, shade->color.g, shade->color.b, shade->color.a * alpha);
		cairo_mask_surface(copy, source, pad, pad);
		cairo_destroy(copy);
		blur(dark, shade->blur);
		// The extra 1.4 makes it look like Chrome's shadow.
		cairo_set_source_surface(cr, dark, dx + shade->x - pad + 1.4, dy + shade->y - pad + 1.4);
		cairo_paint(cr);
		cairo_surface_destroy(dark);
	}
	cairo_set_source_surface(cr, source, dx, dy);
	cairo_pattern_set_filter(cairo_get_source(cr), CAIRO_FILTER_GOOD);
	cairo_paint_with_alpha(cr, alpha);
	if (scaled) cairo_surface_destroy(scaled);
}

static double lanczos(double x) {
	x = fabs(x);
	if (x < 1e-9) return 1;
	return x < 3 ? 3 * sin(M_PI * x) * sin(M_PI * x / 3) / (M_PI * M_PI * x * x) : 0;
}

static double cubic(double x) {
	x = fabs(x);
	return x < 1 ? (1.5 * x - 2.5) * x * x + 1 : x < 2 ? ((-0.5 * x + 2.5) * x - 4) * x + 2 : 0;
}

// A filter says for every new pixel which old pixels it mixes, and how.
typedef struct { int count, *first; float *weights; } filter;

// make_filter needs the ratio of both sizes because "to" is rounded: what that
// adds or takes away is shared by both ends.
static int make_filter(filter *f, int to, int from, double ratio) {
	double scale = fmax(ratio, 1);
	double reach = (ratio > 1 ? 3 : 2) * scale;
	f->count = 2 * ceil(reach) + 1;
	f->first = malloc(to * sizeof *f->first);
	f->weights = malloc((size_t)to * f->count * sizeof *f->weights);
	if (!f->first || !f->weights) return 0;
	for (int i = 0; i < to; i++) {
		double center = (i + 0.5 - to / 2.0) * ratio + from / 2.0 - 0.5, sum = 0;
		float *weights = f->weights + (size_t)i * f->count;
		f->first[i] = ceil(center - reach);
		for (int j = 0; j < f->count; j++) {
			double distance = (f->first[i] + j - center) / scale;
			sum += weights[j] = ratio > 1 ? lanczos(distance) : cubic(distance);
		}
		for (int j = 0; j < f->count; j++) weights[j] /= sum;
	}
	return 1;
}

static int within(int value, int size) { return value < 0 ? 0 : value < size ? value : size - 1; }

// canvas_resize fills a surface with a picture that is "ratio" times as large:
// Lanczos to make it smaller and cubic to make it larger, like sharp.
void canvas_resize(cairo_surface_t *to, cairo_surface_t *from, double ratio) {
	int width = cairo_image_surface_get_width(to), height = cairo_image_surface_get_height(to);
	int oldwidth = cairo_image_surface_get_width(from), oldheight = cairo_image_surface_get_height(from);
	int stride = cairo_image_surface_get_stride(to), oldstride = cairo_image_surface_get_stride(from);
	cairo_surface_flush(from);
	cairo_surface_flush(to);
	const unsigned char *source = cairo_image_surface_get_data(from);
	unsigned char *target = cairo_image_surface_get_data(to);
	filter across = {0}, down = {0};
	float *row = malloc((size_t)oldwidth * 4 * sizeof *row);
	int ok = make_filter(&across, width, oldwidth, ratio) && make_filter(&down, height, oldheight, ratio) && row;
	for (int y = 0; ok && y < height; y++, target += stride) {
		for (int i = 0; i < oldwidth * 4; i++) row[i] = 0;
		for (int j = 0; j < down.count; j++) {
			float weight = down.weights[(size_t)y * down.count + j];
			if (weight == 0) continue;
			const unsigned char *line = source + (size_t)within(down.first[y] + j, oldheight) * oldstride;
			for (int i = 0; i < oldwidth * 4; i++) row[i] += weight * line[i];
		}
		for (int x = 0; x < width; x++) {
			const float *weights = across.weights + (size_t)x * across.count;
			float sum[4] = {0};
			for (int j = 0; j < across.count; j++) {
				const float *pixel = row + within(across.first[x] + j, oldwidth) * 4;
				for (int i = 0; i < 4; i++) sum[i] += weights[j] * pixel[i];
			}
			// No colour may exceed the opacity.
			int alpha = fminf(fmaxf(sum[3] + 0.5f, 0), 255);
			for (int i = 0; i < 3; i++) target[x * 4 + i] = fminf(fmaxf(sum[i] + 0.5f, 0), alpha);
			target[x * 4 + 3] = alpha;
		}
	}
	free(row);
	free(across.first), free(across.weights);
	free(down.first), free(down.weights);
	cairo_surface_mark_dirty(to);
	if (!ok) cairo_surface_finish(to); // Out of memory: drawing on it reports an error.
}

// Pango's default font map belongs to a thread, and Go moves between threads.
static PangoFontMap *fonts(void) {
	static PangoFontMap *map;
	if (!map) map = pango_cairo_font_map_new();
	return map;
}

PangoLayout *canvas_layout(cairo_t *cr) {
	PangoContext *context = pango_font_map_create_context(fonts());
	pango_cairo_update_context(cr, context);
	pango_context_set_round_glyph_positions(context, FALSE); // Rounding makes text too wide or too narrow.
	PangoLayout *layout = pango_layout_new(context);
	g_object_unref(context);
	pango_layout_set_auto_dir(layout, FALSE);
	return layout;
}

void canvas_font(PangoLayout *layout, const char *family, int weight, int italic, double size) {
	PangoFontDescription *font = pango_font_description_new();
	pango_font_description_set_family_static(font, family);
	pango_font_description_set_weight(font, weight);
	pango_font_description_set_style(font, italic ? PANGO_STYLE_ITALIC : PANGO_STYLE_NORMAL);
	pango_font_description_set_absolute_size(font, size * PANGO_SCALE);
	pango_layout_set_font_description(layout, font);
	pango_font_description_free(font);
}

text_size canvas_measure(cairo_t *cr, PangoLayout *layout, const char *text, int length) {
	PangoRectangle ink, logical;
	pango_layout_set_text(layout, text, length);
	pango_cairo_update_layout(cr, layout);
	pango_layout_get_extents(layout, &ink, &logical);
	int baseline = pango_layout_get_baseline(layout);
	const double scale = 1.0 / PANGO_SCALE;
	return (text_size){
		.width = logical.width * scale,
		.ink_ascent = (baseline - ink.y) * scale,
		.ink_descent = (ink.y + ink.height - baseline) * scale,
		.ascent = (baseline + logical.y) * scale,
		.descent = (logical.y + logical.height - baseline) * scale,
	};
}

void canvas_text_path(cairo_t *cr, PangoLayout *layout, const char *text, int length, double x, double y, int align, int middle) {
	pango_context_set_base_dir(pango_layout_get_context(layout), PANGO_DIRECTION_LTR);
	pango_layout_set_text(layout, text, length);
	pango_cairo_update_layout(cr, layout);
	if (align) {
		PangoRectangle logical;
		pango_layout_get_pixel_extents(layout, NULL, &logical);
		x -= align == 1 ? logical.width / 2 : logical.width;
	}
	if (middle) {
		PangoRectangle line;
		pango_layout_line_get_extents(pango_layout_get_line_readonly(layout, 0), NULL, &line);
		y -= line.height / 2.0 / PANGO_SCALE;
	} else {
		y -= (double)pango_layout_get_baseline(layout) / PANGO_SCALE;
	}
	cairo_new_path(cr);
	cairo_move_to(cr, x, y);
	pango_cairo_layout_path(cr, layout);
}

// canvas_show draws the first letter of a text with the colours of its font, in
// a square with the top left corner at (x, y).
void canvas_show(cairo_t *cr, PangoLayout *layout, const char *text, int length, double x, double y, double size) {
	pango_layout_set_text(layout, text, length);
	pango_cairo_update_layout(cr, layout);
	PangoRectangle ink;
	pango_layout_get_extents(layout, &ink, NULL);
	if (ink.width <= 0 || ink.height <= 0) return;
	double scale = size * PANGO_SCALE / fmax(ink.width, ink.height);
	cairo_save(cr);
	cairo_translate(cr, x + (size - ink.width * scale / PANGO_SCALE) / 2, y + (size - ink.height * scale / PANGO_SCALE) / 2);
	cairo_scale(cr, scale, scale);
	cairo_move_to(cr, -(double)ink.x / PANGO_SCALE, -(double)ink.y / PANGO_SCALE);
	pango_cairo_show_layout(cr, layout);
	cairo_restore(cr);
}
