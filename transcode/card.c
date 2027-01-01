// Opens the graphics card. convert.c has the work it does: it decodes and shrinks what is expensive to decode, and encodes.
#include "ffmpeg.h"

#include <libavutil/hwcontext.h>

static const struct { enum AVHWDeviceType type; tc_card card; } kinds[] = {
	{AV_HWDEVICE_TYPE_VAAPI, {.name = "VAAPI", .scale = "scale_vaapi", .encoder = "h264_vaapi", .format = AV_PIX_FMT_VAAPI}},
	{AV_HWDEVICE_TYPE_D3D11VA, {.name = "Direct3D 11", .scale = "scale_d3d11", .encoder = "h264_mf", .format = AV_PIX_FMT_NV12}},
};

// tc_open_card returns NULL when there is no card, no driver, or FFmpeg was built without this.
tc_card *tc_open_card(void)
{
	for (int i = 0; i < FF_ARRAY_ELEMS(kinds); i++) {
		AVBufferRef *device = NULL;
		if (av_hwdevice_ctx_create(&device, kinds[i].type, NULL, NULL, 0) < 0) continue;
		tc_card *card = av_mallocz(sizeof(*card));
		if (!card) return NULL;
		*card = kinds[i].card;
		card->device = device;
		return card;
	}
	return NULL;
}

// tc_card_failed ends the use of some parts of it, for all films.
void tc_card_failed(tc_card *card, int parts) { card->failed |= parts; }
