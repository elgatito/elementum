// Turns a film into segments of MPEG-TS or MP4, from one of its cuts on. The picture and the sound are each copied or converted.
//
// Packets wait in one queue for the picture and one for the sound, with times of the output, and leave them in the order
// of time. A cut is made there, so a segment has the same packets whichever segment the run began with.
#include "_cgo_export.h"

#include <libavcodec/avcodec.h>
#include <libavfilter/avfilter.h>
#include <libavfilter/buffersink.h>
#include <libavfilter/buffersrc.h>
#include <libavutil/audio_fifo.h>
#include <libavutil/avstring.h>
#include <libavutil/dovi_meta.h>
#include <libavutil/fifo.h>
#include <libavutil/hwcontext.h>
#include <libavutil/opt.h>
#include <libavutil/pixdesc.h>
#include <libswresample/swresample.h>

#define TRY(x) do { if ((ret = (x)) < 0) goto end; } while (0)

#define RATE 48000
#define TS 90000
#define OFFSET (10 * TS) // the first times would be negative with B-frames
#define MAX_AHEAD (3 * TS) // how far one queue may run ahead while the other one is empty

static const AVRational ts_base = {1, TS}, rate_base = {1, RATE};

typedef struct { AVFifo *pkts; int64_t last; int eof; } queue;

typedef struct {
	tc_job *j;
	uintptr_t run;
	AVFormatContext *out;
	AVStream *vin, *ain, *vout, *aout;
	queue v, a;
	int next;     // the cut to come
	int started;  // the picture has reached the first cut
	int64_t from; // time of the first cut

	// sound
	AVCodecContext *adec, *aenc;
	SwrContext *swr;
	AVFrame *swr_in; // the format swr was made for
	AVAudioFifo *fifo;
	int64_t apts;          // of the first sample in fifo, NOPTS before the first
	int sounding;          // samples have been added
	double sound_time;     // a raw file entered by position has no times: counted here, else -1
	int sound_size;        // of its smallest frame, less is a rest of one

	// picture
	AVCodecContext *vdec, *venc;
	AVFilterGraph *graph;
	AVFilterContext *src, *sink;
	AVFrame *shape; // the kind of frame the graph was made for
	int level, graph_level, next_key; // the level asked for, and the one in use
	int allowed, card; // the parts that the graphics card may do, and the ones it does
	int trial;         // see try_card

	AVCodecContext *subs[TC_STREAMS];
} conv;

static int64_t cut_time(conv *c, int n) { return n < c->j->nb_cuts ? OFFSET + llrint(c->j->cuts[n] * TS) : INT64_MAX; }

static double start_of(AVFormatContext *in)
{
	// MPEG-TS starts at any time, the others count from 0
	return av_match_name("mpegts", in->iformat->name) || av_match_name("mpeg", in->iformat->name) ? (in->start_time == AV_NOPTS_VALUE ? 0 : in->start_time / (double)AV_TIME_BASE) : 0;
}

static int64_t shift_of(AVFormatContext *in) { return OFFSET - llrint(start_of(in) * TS); }

static int push(queue *q, AVPacket *pkt)
{
	AVPacket *p = av_packet_alloc();
	if (!p) return AVERROR(ENOMEM);
	av_packet_move_ref(p, pkt);
	if (p->dts != AV_NOPTS_VALUE) q->last = p->dts;
	int ret = av_fifo_write(q->pkts, &p, 1);
	if (ret < 0) av_packet_free(&p);
	return ret;
}

static AVPacket *head(queue *q)
{
	AVPacket *p = NULL;
	return av_fifo_peek(q->pkts, &p, 1, 0) < 0 ? NULL : p;
}

static int64_t span(queue *q)
{
	AVPacket *p = head(q);
	return p ? q->last - p->dts : 0;
}

/* sound */

static int encode_audio(conv *c, AVFrame *frame)
{
	int ret = avcodec_send_frame(c->aenc, frame);
	AVPacket *pkt = av_packet_alloc();
	if (!pkt) return AVERROR(ENOMEM);
	while (ret >= 0 && (ret = avcodec_receive_packet(c->aenc, pkt)) >= 0) {
		av_packet_rescale_ts(pkt, rate_base, ts_base);
		pkt->pts += OFFSET;
		pkt->dts = pkt->pts;
		if (pkt->pts < c->from) av_packet_unref(pkt); // the encoder's run-up
		else ret = push(&c->a, pkt);
	}
	av_packet_free(&pkt);
	return ret == AVERROR(EAGAIN) || ret == AVERROR_EOF ? 0 : ret;
}

static int add_samples(conv *c, uint8_t **data, int n)
{
	int ret = av_audio_fifo_write(c->fifo, (void **)data, n);
	AVFrame *f = NULL;
	int size = c->aenc->frame_size;
	while (ret >= 0 && av_audio_fifo_size(c->fifo) >= size) {
		if (!(f = av_frame_alloc())) return AVERROR(ENOMEM);
		f->format = c->aenc->sample_fmt;
		f->sample_rate = RATE;
		f->nb_samples = size;
		f->pts = c->apts;
		if ((ret = av_channel_layout_copy(&f->ch_layout, &c->aenc->ch_layout)) >= 0 && (ret = av_frame_get_buffer(f, 0)) >= 0) {
			av_audio_fifo_read(c->fifo, (void **)f->data, size);
			c->apts += size;
			ret = encode_audio(c, f);
		}
		av_frame_free(&f);
	}
	return ret;
}

// add_sound puts converted samples where their time is: frames of the output begin at whole multiples of their size since the
// start of the film, whichever run makes them.
static int add_sound(conv *c, AVFrame *f, int64_t pts)
{
	int ret = 0, size = c->aenc->frame_size, skip = 0;
	if (c->apts == AV_NOPTS_VALUE) {
		// The encoder needs a few frames of run-up, their packets are dropped
		int64_t from = FFMAX(av_rescale(c->from - OFFSET, RATE, TS) - 3 * size, pts);
		c->apts = from < 0 ? -((-from) / size) * size : (from + size - 1) / size * size;
	}
	// Times of MKV are rounded to 1 ms: only the first sample is put exactly at its place, later only real holes count
	int64_t gap = pts - (c->apts + av_audio_fifo_size(c->fifo)), some = c->sounding ? RATE / 10 : 0;
	if (gap < -some) skip = FFMIN(-gap, f->nb_samples);
	else if (gap > some) { // silence
		uint8_t *data[AV_NUM_DATA_POINTERS] = {0};
		int n = FFMIN(gap, 60 * RATE);
		TRY(av_samples_alloc(data, NULL, c->aenc->ch_layout.nb_channels, n, c->aenc->sample_fmt, 0));
		av_samples_set_silence(data, 0, n, c->aenc->ch_layout.nb_channels, c->aenc->sample_fmt);
		ret = add_samples(c, data, n);
		av_freep(&data[0]);
		if (ret < 0) goto end;
	}
	if (skip < f->nb_samples) {
		c->sounding = 1;
		uint8_t *data[AV_NUM_DATA_POINTERS];
		for (int i = 0; i < AV_NUM_DATA_POINTERS; i++) data[i] = f->data[i] ? f->data[i] + skip * av_get_bytes_per_sample(c->aenc->sample_fmt) : NULL;
		ret = add_samples(c, data, f->nb_samples - skip); // both encoders take planar samples
	}
end:
	return ret;
}

static int decode_audio(conv *c, AVPacket *pkt)
{
	int ret;
	AVFrame *f = av_frame_alloc(), *o = av_frame_alloc();
	if (!f || !o) TRY(AVERROR(ENOMEM));
	avcodec_send_packet(c->adec, pkt); // a damaged packet is skipped
	while ((ret = avcodec_receive_frame(c->adec, f)) >= 0) {
		if (f->pts == AV_NOPTS_VALUE) continue;
		if (!c->swr || f->format != c->swr_in->format || f->sample_rate != c->swr_in->sample_rate || av_channel_layout_compare(&f->ch_layout, &c->swr_in->ch_layout)) {
			swr_free(&c->swr);
			if (!f->ch_layout.nb_channels) continue;
			if (f->ch_layout.order == AV_CHANNEL_ORDER_UNSPEC) av_channel_layout_default(&f->ch_layout, f->ch_layout.nb_channels);
			TRY(swr_alloc_set_opts2(&c->swr, &c->aenc->ch_layout, c->aenc->sample_fmt, RATE, &f->ch_layout, f->format, f->sample_rate, 0, NULL));
			TRY(swr_init(c->swr));
			c->swr_in->format = f->format;
			c->swr_in->sample_rate = f->sample_rate;
			TRY(av_channel_layout_copy(&c->swr_in->ch_layout, &f->ch_layout));
		}
		int64_t pts = av_rescale_q(f->pts, c->adec->pkt_timebase, rate_base) - swr_get_delay(c->swr, RATE);
		av_frame_unref(o);
		o->format = c->aenc->sample_fmt;
		o->sample_rate = RATE;
		TRY(av_channel_layout_copy(&o->ch_layout, &c->aenc->ch_layout));
		if (swr_convert_frame(c->swr, o, f) < 0 || !o->nb_samples) continue;
		TRY(add_sound(c, o, pts));
	}
	ret = ret == AVERROR(EAGAIN) || ret == AVERROR_EOF ? 0 : ret;
end:
	av_frame_free(&f);
	av_frame_free(&o);
	return ret;
}

static int open_audio(conv *c)
{
	int ret;
	const AVCodec *d = avcodec_find_decoder(c->ain->codecpar->codec_id), *e = avcodec_find_encoder_by_name(c->j->audio_encoder);
	if (!d) return AVERROR_DECODER_NOT_FOUND;
	if (!e) return AVERROR_ENCODER_NOT_FOUND;
	if (!(c->adec = avcodec_alloc_context3(d)) || !(c->aenc = avcodec_alloc_context3(e)) || !(c->swr_in = av_frame_alloc())) return AVERROR(ENOMEM);
	TRY(avcodec_parameters_to_context(c->adec, c->ain->codecpar));
	c->adec->pkt_timebase = ts_base;
	TRY(avcodec_open2(c->adec, d, NULL));
	int ac3 = e->id == AV_CODEC_ID_AC3;
	c->aenc->ch_layout = c->j->channels == 6 ? (AVChannelLayout)AV_CHANNEL_LAYOUT_5POINT1_BACK : c->j->channels == 1 ? (AVChannelLayout)AV_CHANNEL_LAYOUT_MONO : (AVChannelLayout)AV_CHANNEL_LAYOUT_STEREO;
	c->aenc->sample_rate = RATE;
	c->aenc->sample_fmt = AV_SAMPLE_FMT_FLTP;
	c->aenc->time_base = rate_base;
	c->aenc->bit_rate = c->j->channels == 6 ? (ac3 ? 640000 : 384000) : 192000;
	TRY(avcodec_open2(c->aenc, e, NULL));
	if (!(c->fifo = av_audio_fifo_alloc(AV_SAMPLE_FMT_FLTP, c->aenc->ch_layout.nb_channels, 8 * c->aenc->frame_size))) TRY(AVERROR(ENOMEM));
	c->apts = AV_NOPTS_VALUE;
end:
	return ret;
}

/* picture */

static const int level_width[TC_LEVELS] = {1920, 1280, 854}, level_height[TC_LEVELS] = {1080, 720, 480};

static int new_graph(conv *c, const AVFrame *f, int w, int h)
{
	int ret;
	char spec[512] = "";
	tc_card *card = c->j->card;
	const char *format = "yuv420p";
	enum AVCodecID id = c->vdec->codec_id;
	AVDOVIDecoderConfigurationRecord *dovi = NULL;
	const AVPacketSideData *sd = av_packet_side_data_get(c->vin->codecpar->coded_side_data, c->vin->codecpar->nb_coded_side_data, AV_PKT_DATA_DOVI_CONF);
	if (sd) dovi = (AVDOVIDecoderConfigurationRecord *)sd->data;
	int dv5 = dovi && !dovi->dv_bl_signal_compatibility_id; // its own colours, no player without Dolby Vision knows them
	int hdr = dv5 || f->color_trc == AVCOL_TRC_SMPTE2084 || f->color_trc == AVCOL_TRC_ARIB_STD_B67;
	int may_interlace = id == AV_CODEC_ID_H264 || id == AV_CODEC_ID_MPEG2VIDEO || id == AV_CODEC_ID_MPEG1VIDEO || id == AV_CODEC_ID_VC1 || id == AV_CODEC_ID_WMV3 || id == AV_CODEC_ID_MPEG4;

	AVBufferSrcParameters *p = av_buffersrc_parameters_alloc();
	avfilter_graph_free(&c->graph);
	if (!p || !(c->graph = avfilter_graph_alloc())) TRY(AVERROR(ENOMEM));
	c->graph->nb_threads = c->j->threads;
	if (!(c->src = avfilter_graph_alloc_filter(c->graph, avfilter_get_by_name("buffer"), "in"))) TRY(AVERROR(ENOMEM));
	p->format = f->format;
	p->width = f->width;
	p->height = f->height;
	p->time_base = ts_base;
	p->sample_aspect_ratio = f->sample_aspect_ratio;
	p->color_space = f->colorspace;
	p->color_range = f->color_range;
	p->hw_frames_ctx = f->hw_frames_ctx;
	TRY(av_buffersrc_parameters_set(c->src, p));
	TRY(avfilter_init_str(c->src, NULL));
	TRY(avfilter_graph_create_filter(&c->sink, avfilter_get_by_name("buffersink"), "out", NULL, NULL, c->graph));

	// Cards refuse to encode very small pictures, which cost nothing anyway
	c->card = (f->hw_frames_ctx ? TC_DECODES : 0) | (c->allowed & TC_ENCODES && h >= 360 ? TC_ENCODES : 0);
	if (c->card & TC_ENCODES) format = "nv12";
	// The card shrinks the picture before it is copied out of its memory, a whole 4K one takes longer to copy than to decode
	if (f->hw_frames_ctx) av_strlcatf(spec, sizeof(spec), "%s=w=%d:h=%d,hwdownload,format=%s,", card->scale, w, h, av_get_pix_fmt_name(((AVHWFramesContext *)f->hw_frames_ctx->data)->sw_format));
	if (may_interlace) av_strlcat(spec, "bwdif=mode=send_frame:deint=interlaced,", sizeof(spec));
	if (dv5) av_strlcat(spec, "setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc,", sizeof(spec));
	if (!f->hw_frames_ctx) av_strlcatf(spec, sizeof(spec), "scale=%d:%d:flags=bilinear,", w, h);
	// Dolby Vision in a format that is not planar would end the program
	if (hdr && !c->trial) av_strlcat(spec, "tonemapx=tonemap=bt2390:desat=0:peak=100:t=bt709:m=bt709:p=bt709:format=yuv420p,", sizeof(spec));
	av_strlcatf(spec, sizeof(spec), "format=pix_fmts=%s:color_ranges=tv", format);
	if (c->card & TC_ENCODES && card->format != AV_PIX_FMT_NV12) av_strlcat(spec, ",hwupload", sizeof(spec));
	AVFilterInOut *o = avfilter_inout_alloc(), *i = avfilter_inout_alloc();
	if (!o || !i) {
		avfilter_inout_free(&o);
		avfilter_inout_free(&i);
		TRY(AVERROR(ENOMEM));
	}
	*o = (AVFilterInOut){av_strdup("in"), c->src, 0, NULL};
	*i = (AVFilterInOut){av_strdup("out"), c->sink, 0, NULL};
	ret = avfilter_graph_parse_ptr(c->graph, spec, &i, &o, NULL);
	avfilter_inout_free(&o);
	avfilter_inout_free(&i);
	for (unsigned k = 0; ret >= 0 && c->card && k < c->graph->nb_filters; k++)
		if (!(c->graph->filters[k]->hw_device_ctx = av_buffer_ref(card->device))) ret = AVERROR(ENOMEM);
	if (ret >= 0) ret = avfilter_graph_config(c->graph, NULL);
end:
	av_free(p);
	return ret;
}

static int receive_video(conv *c)
{
	int ret;
	AVPacket *pkt = av_packet_alloc();
	if (!pkt) return AVERROR(ENOMEM);
	while ((ret = avcodec_receive_packet(c->venc, pkt)) >= 0) {
		if (pkt->dts == AV_NOPTS_VALUE) pkt->dts = pkt->pts;
		TRY(push(&c->v, pkt));
	}
	ret = ret == AVERROR(EAGAIN) || ret == AVERROR_EOF ? 0 : ret;
end:
	av_packet_free(&pkt);
	return ret;
}

static int new_encoder(conv *c, const AVFrame *f)
{
	int ret, card = c->card & TC_ENCODES;
	const AVCodec *e = avcodec_find_encoder_by_name(card ? c->j->card->encoder : "libopenh264");
	if (!e) return AVERROR_ENCODER_NOT_FOUND;
	if (c->venc) {
		avcodec_send_frame(c->venc, NULL);
		TRY(receive_video(c));
		avcodec_free_context(&c->venc);
	}
	if (!(c->venc = avcodec_alloc_context3(e))) return AVERROR(ENOMEM);
	c->venc->width = f->width;
	c->venc->height = f->height;
	c->venc->pix_fmt = f->format;
	c->venc->sample_aspect_ratio = f->sample_aspect_ratio;
	c->venc->time_base = ts_base;
	c->venc->framerate = av_guess_frame_rate(c->j->film, c->vin, NULL);
	if (c->venc->framerate.num <= 0 || av_q2d(c->venc->framerate) > 60) c->venc->framerate = (AVRational){25, 1};
	c->venc->bit_rate = f->width * f->height > 1280 * 720 ? 8000000 : f->width * f->height > 854 * 480 ? 4000000 : 2000000;
	c->venc->rc_max_rate = c->venc->bit_rate * 3 / 2;
	// Keyframes only at the cuts
	if (card) {
		c->venc->gop_size = 1000; // 0 would be keyframes only
		c->venc->max_b_frames = 0;
		c->venc->profile = AV_PROFILE_H264_HIGH;
		if (f->hw_frames_ctx && !(c->venc->hw_frames_ctx = av_buffer_ref(f->hw_frames_ctx))) TRY(AVERROR(ENOMEM));
	} else {
		c->venc->gop_size = 0;
		c->venc->thread_count = c->venc->slices = FFMIN(c->j->threads, 4); // it gives each thread a slice, and uses one thread without them
	}
	c->venc->color_range = AVCOL_RANGE_MPEG;
	c->venc->colorspace = f->colorspace;
	c->venc->color_primaries = f->color_primaries;
	c->venc->color_trc = f->color_trc;
	if (card) { // of h264_mf, the others do not have these
		av_opt_set(c->venc->priv_data, "hw_encoding", "1", 0); // else Windows can take its own encoder, which is slower than OpenH264
		av_opt_set(c->venc->priv_data, "rate_control", "pc_vbr", 0);
		av_opt_set(c->venc->priv_data, "scenario", "camera_record", 0); // it drops no frames
	} else {
		av_opt_set(c->venc->priv_data, "profile", "high", 0);
		av_opt_set(c->venc->priv_data, "coder", "cabac", 0);
		av_opt_set(c->venc->priv_data, "rc_mode", "bitrate", 0);
	}
	TRY(avcodec_open2(c->venc, e, NULL));
end:
	return ret;
}

static int encode_video(conv *c, AVFrame *f)
{
	int ret;
	f->pict_type = AV_PICTURE_TYPE_NONE;
	if (!c->venc || f->width != c->venc->width || f->height != c->venc->height || (f->hw_frames_ctx && f->hw_frames_ctx->data != c->venc->hw_frames_ctx->data)) {
		TRY(new_encoder(c, f));
		f->pict_type = AV_PICTURE_TYPE_I;
	}
	if (f->pts >= cut_time(c, c->next_key)) f->pict_type = AV_PICTURE_TYPE_I;
	while (f->pts >= cut_time(c, c->next_key)) c->next_key++;
	TRY(avcodec_send_frame(c->venc, f));
	ret = receive_video(c);
end:
	if (ret < 0 && c->card & TC_ENCODES) c->j->card_failed = TC_ENCODES;
	return ret;
}

// filter_video sends a decoded frame, NULL at the end, through the filters to the encoder.
static int filter_video(conv *c, AVFrame *f)
{
	int ret = 0;
	AVFrame *o = av_frame_alloc();
	if (!o) return AVERROR(ENOMEM);
	int level = !c->graph || (f && f->pts >= cut_time(c, c->next_key)) ? c->level : c->graph_level; // a segment has one size
	if (f && (!c->graph || level != c->graph_level || f->width != c->shape->width || f->height != c->shape->height || f->format != c->shape->format ||
	          f->colorspace != c->shape->colorspace || f->color_range != c->shape->color_range || f->color_trc != c->shape->color_trc ||
	          (f->hw_frames_ctx && f->hw_frames_ctx->data != c->shape->hw_frames_ctx->data))) {
		int w = f->width, h = f->height;
		if (w > level_width[level] || h > level_height[level]) {
			double k = FFMIN(level_width[level] / (double)w, level_height[level] / (double)h);
			w = lrint(w * k);
			h = lrint(h * k);
		}
		if (c->graph && av_buffersrc_add_frame(c->src, NULL) >= 0) TRY(filter_video(c, NULL)); // the frames that are in the old one
		TRY(new_graph(c, f, FFMAX(w & ~1, 16), FFMAX(h & ~1, 16)));
		c->graph_level = level;
		av_frame_unref(c->shape);
		c->shape->width = f->width;
		c->shape->height = f->height;
		c->shape->format = f->format;
		c->shape->colorspace = f->colorspace;
		c->shape->color_range = f->color_range;
		c->shape->color_trc = f->color_trc;
		TRY(av_buffer_replace(&c->shape->hw_frames_ctx, f->hw_frames_ctx));
		c->vdec->skip_loop_filter = level ? AVDISCARD_ALL : AVDISCARD_DEFAULT;
	}
	if (f) TRY(av_buffersrc_add_frame(c->src, f));
	if (!c->graph) goto end;
	while ((ret = av_buffersink_get_frame(c->sink, o)) >= 0) {
		o->pts = av_rescale_q(o->pts, av_buffersink_get_time_base(c->sink), ts_base); // bwdif counts in halves
		if (o->pts >= c->from) TRY(encode_video(c, o));
		av_frame_unref(o);
	}
	ret = ret == AVERROR(EAGAIN) || ret == AVERROR_EOF ? 0 : ret;
end:
	if (ret < 0 && !c->j->card_failed) c->j->card_failed = c->card & TC_DECODES ? TC_DECODES : c->card;
	av_frame_free(&o);
	return ret;
}

static int decode_video(conv *c, AVPacket *pkt)
{
	int ret;
	AVFrame *f = av_frame_alloc();
	if (!f) return AVERROR(ENOMEM);
	ret = avcodec_send_packet(c->vdec, pkt); // a damaged packet is skipped
	if (c->vdec->hw_device_ctx && ret < 0 && ret != AVERROR_INVALIDDATA && ret != AVERROR(EAGAIN) && ret != AVERROR_EOF) {
		c->j->card_failed = TC_DECODES; // it would fail for all others too
		goto end;
	}
	while ((ret = avcodec_receive_frame(c->vdec, f)) >= 0) {
		f->pts = f->best_effort_timestamp;
		// Frames before the cut are only decoded; a few are needed to deinterlace the first one
		if (f->pts != AV_NOPTS_VALUE && f->pts >= c->from - TS / 5) TRY(filter_video(c, f));
		av_frame_unref(f);
	}
	ret = ret == AVERROR(EAGAIN) || ret == AVERROR_EOF ? 0 : ret;
end:
	av_frame_free(&f);
	return ret;
}

static int open_video(conv *c)
{
	const AVCodec *d = avcodec_find_decoder(c->vin->codecpar->codec_id);
	int ret;
	if (!d) return AVERROR_DECODER_NOT_FOUND;
	if (!(c->vdec = avcodec_alloc_context3(d)) || !(c->shape = av_frame_alloc())) return AVERROR(ENOMEM);
	TRY(avcodec_parameters_to_context(c->vdec, c->vin->codecpar));
	c->vdec->pkt_timebase = ts_base;
	// Each thread holds a frame, and one of a 4K film has 25 MB
	c->vdec->thread_count = c->vdec->width > 1920 ? FFMIN(c->j->threads, 6) : c->j->threads;
	if (c->allowed & TC_DECODES) { // FFmpeg goes on without the card when it does not take this film
		if (!(c->vdec->hw_device_ctx = av_buffer_ref(c->j->card->device))) return AVERROR(ENOMEM);
		c->vdec->extra_hw_frames = 4; // in the filters
	}
	TRY(avcodec_open2(c->vdec, d, NULL));
end:
	return ret;
}

static int finish_video(conv *c)
{
	int ret;
	TRY(decode_video(c, NULL));
	if (c->graph && av_buffersrc_add_frame(c->src, NULL) >= 0) TRY(filter_video(c, NULL));
	if (c->venc) {
		avcodec_send_frame(c->venc, NULL);
		TRY(receive_video(c));
	}
end:
	return ret;
}

/* reading */

static int is_cut(conv *c, AVPacket *p, int n)
{
	// The index of MKV has presentation times, the one of MP4 decode times. A film before its first cut is not cut
	return p->flags & AV_PKT_FLAG_KEY && FFMAX(p->pts, p->dts) >= cut_time(c, n) - TS / 1000;
}

static int read_packet(conv *c, AVFormatContext *in, AVPacket *pkt)
{
	int ret;
	AVStream *st;
	ret = av_read_frame(in, pkt);
	if (ret < 0 && in->pb->error) return in->pb->error; // some demuxers call it the end of the file
	if (ret == AVERROR_EOF || (ret < 0 && in->pb->eof_reached && ret != AVERROR_EXIT)) {
		if (in == c->j->film && c->vdec && !c->v.eof) {
			TRY(finish_video(c));
		}
		if (c->adec && !c->a.eof && in == (c->j->sound ? c->j->sound : c->j->film)) {
			TRY(decode_audio(c, NULL));
			TRY(encode_audio(c, NULL));
		}
		if (in == c->j->film) c->v.eof = 1;
		if (in == c->j->sound || !c->j->sound) c->a.eof = 1;
		return 0;
	}
	if (ret < 0) return ret;

	st = in->streams[pkt->stream_index];
	if (in == c->j->film && pkt->stream_index < TC_STREAMS && c->subs[pkt->stream_index]) {
		tc_lines(c->subs[pkt->stream_index], pkt, pkt->stream_index, start_of(in), c->run);
	} else if (st == c->vin) {
		av_packet_rescale_ts(pkt, st->time_base, ts_base);
		if (pkt->pts != AV_NOPTS_VALUE) pkt->pts += shift_of(in);
		if (pkt->dts != AV_NOPTS_VALUE) pkt->dts += shift_of(in);
		if (c->vdec) {
			c->started = 1;
			TRY(decode_video(c, pkt));
		} else {
			if (pkt->pts == AV_NOPTS_VALUE) pkt->pts = pkt->dts;
			if (pkt->pts == AV_NOPTS_VALUE) goto end;
			if (pkt->dts == AV_NOPTS_VALUE) { // the first ones of MKV with B-frames
				int64_t frame = pkt->duration > 0 ? pkt->duration : TS / 25;
				pkt->dts = c->v.last != AV_NOPTS_VALUE ? c->v.last + frame : pkt->pts - st->codecpar->video_delay * frame;
			}
			if (c->v.last != AV_NOPTS_VALUE && pkt->dts <= c->v.last && pkt->dts > c->v.last - TS) pkt->dts = c->v.last + 1;
			if (!c->started && !(c->j->first ? is_cut(c, pkt, c->j->first) : pkt->flags & AV_PKT_FLAG_KEY)) goto end;
			c->started = 1;
			TRY(push(&c->v, pkt));
		}
	} else if (st == c->ain) {
		if (c->sound_time >= 0) {
			if (pkt->size < c->sound_size) goto end;
			pkt->pts = pkt->dts = OFFSET + llrint(c->sound_time * TS);
			c->sound_time += pkt->duration * av_q2d(st->time_base);
			pkt->duration = av_rescale_q(pkt->duration, st->time_base, ts_base);
		} else {
			if (pkt->pts == AV_NOPTS_VALUE) pkt->pts = pkt->dts;
			if (pkt->pts == AV_NOPTS_VALUE) goto end;
			av_packet_rescale_ts(pkt, st->time_base, ts_base);
			pkt->pts += shift_of(in);
			pkt->dts = pkt->pts;
		}
		if (c->adec) {
			pkt->pts -= OFFSET; // sound is counted from the start of the film
			pkt->dts = pkt->pts;
			TRY(decode_audio(c, pkt));
		} else if (pkt->pts >= c->from) TRY(push(&c->a, pkt));
	}
	ret = 0;
end:
	av_packet_unref(pkt);
	return ret;
}

// seek_sound enters a file of raw sound by position. FFmpeg would read such a file from its start, in a torrent all of that
// had to be downloaded. It works for a constant bitrate; the time of the first packet is then known from its number.
static int seek_sound(conv *c, AVFormatContext *in, double t)
{
	AVPacket *pkt = av_packet_alloc();
	int64_t first = -1, bytes = 0;
	int ret = 0, n = 0, min = INT_MAX, max = 0;
	double length = 0;
	const char *name = in->iformat->name;
	if (!pkt) return AVERROR(ENOMEM);
	if (strcmp(name, "ac3") && strcmp(name, "eac3") && strcmp(name, "dts") && strcmp(name, "mp3")) goto end;
	TRY(av_seek_frame(in, -1, 0, AVSEEK_FLAG_BYTE));
	for (; n < 60 && av_read_frame(in, pkt) >= 0; n++, av_packet_unref(pkt)) {
		if (first < 0) first = FFMAX(pkt->pos, 0);
		bytes += pkt->size;
		length += pkt->duration * av_q2d(c->ain->time_base);
		min = FFMIN(min, pkt->size);
		max = FFMAX(max, pkt->size);
	}
	if (n < 60 || max - min > 2 || length <= 0) goto end;
	double frame = length / n, size = bytes / (double)n;
	int64_t k = FFMAX(0, (int64_t)(t / frame) - 8);
	// Frames of MP3 differ by a byte: two bytes early, and the parser goes on to the next frame
	TRY(av_seek_frame(in, -1, FFMAX(0, first + (int64_t)(k * size) - (k && max > min ? 2 : 0)), AVSEEK_FLAG_BYTE));
	c->sound_time = k * frame;
	c->sound_size = min;
	av_packet_free(&pkt);
	return 1;
end:
	av_packet_free(&pkt);
	return ret;
}

// seek_time goes to a keyframe before a time of the film. The first sound can be a little before 0
static int seek_time(AVFormatContext *in, AVStream *st, double t)
{
	double base = av_q2d(st->time_base);
	int ret = av_seek_frame(in, st->index, llrint((start_of(in) + t) / base), AVSEEK_FLAG_BACKWARD);
	return ret < 0 && t < 0 ? av_seek_frame(in, st->index, llrint(start_of(in) / base), AVSEEK_FLAG_BACKWARD) : ret;
}

static int seek_all(conv *c)
{
	tc_job *j = c->j;
	int ret = 0;
	double t = j->cuts[j->first];
	AVFormatContext *inputs[2] = {j->film, j->sound};
	for (int i = 0; i < 2; i++) { // a run that was stopped leaves an error behind
		if (!inputs[i]) continue;
		inputs[i]->pb->error = 0;
		inputs[i]->pb->eof_reached = 0;
	}
	if (j->sound) {
		TRY(seek_sound(c, j->sound, t));
		if (!ret) TRY(seek_time(j->sound, c->ain, t - 0.2));
	}
	// Exactly the time of a keyframe can land one keyframe early in MP4, so a little before it, and packets are dropped up to it.
	// Without an index the seek lands anywhere: further before it, to have a keyframe there
	if (!j->first && j->fresh) return 0;
	double before = j->indexed && !j->encode_video ? 0.1 : j->indexed ? 0.2 : j->encode_video ? 4 : 0.5;
	ret = seek_time(j->film, c->vin, t - before);
end:
	return ret;
}

/* writing */

static int make_cut(conv *c, int n)
{
	int level, ret;
	TRY(av_write_frame(c->out, NULL)); // sound that waits for a full packet
	avio_flush(c->out->pb);
	level = goCut(c->run, n, c->card);
	if (level < 0) return AVERROR_EXIT;
	c->level = FFMIN(level, TC_LEVELS - 1);
	av_opt_set(c->out->priv_data, "mpegts_flags", "+resend_headers", 0);
end:
	return ret;
}

static int write_head(conv *c, queue *q, AVStream *st)
{
	AVPacket *p = NULL;
	av_fifo_read(q->pkts, &p, 1);
	p->stream_index = st->index;
	p->pos = -1;
	av_packet_rescale_ts(p, ts_base, st->time_base);
	p->time_base = st->time_base;
	int ret = av_write_frame(c->out, p);
	av_packet_free(&p);
	if (ret == AVERROR_INVALIDDATA || ret == AVERROR(EINVAL)) ret = 0; // times that go back, in a damaged file
	return c->out->pb->error < 0 ? c->out->pb->error : ret;
}

static int write_cb(void *run, const uint8_t *buf, int n) { return goWrite((uintptr_t)run, (uint8_t *)buf, n); }

static int open_output(conv *c)
{
	int ret;
	uint8_t *buf = av_malloc(1 << 16);
	AVDictionary *opts = NULL;
	if (!buf) return AVERROR(ENOMEM);
	TRY(avformat_alloc_output_context2(&c->out, NULL, c->j->fragments ? "mp4" : "mpegts", NULL));
	if (!(c->out->pb = avio_alloc_context(buf, 1 << 16, 1, (void *)c->run, NULL, write_cb, NULL))) TRY(AVERROR(ENOMEM));
	buf = NULL;
	c->out->flags |= AVFMT_FLAG_CUSTOM_IO;
	c->out->max_delay = 700000; // of the clock before the pictures, the same as from the ffmpeg program
	c->out->avoid_negative_ts = AVFMT_AVOID_NEG_TS_DISABLED;
	if (!(c->vout = avformat_new_stream(c->out, NULL))) TRY(AVERROR(ENOMEM));
	if (c->vdec) {
		c->vout->codecpar->codec_type = AVMEDIA_TYPE_VIDEO;
		c->vout->codecpar->codec_id = AV_CODEC_ID_H264;
		c->vout->codecpar->width = 1920; // only has to be there
		c->vout->codecpar->height = 1080;
	} else {
		TRY(avcodec_parameters_copy(c->vout->codecpar, c->vin->codecpar));
		c->vout->codecpar->codec_tag = 0;
		// Without its data a Dolby Vision film is played as HDR10
		av_packet_side_data_remove(c->vout->codecpar->coded_side_data, &c->vout->codecpar->nb_coded_side_data, AV_PKT_DATA_DOVI_CONF);
	}
	if (c->ain) {
		if (!(c->aout = avformat_new_stream(c->out, NULL))) TRY(AVERROR(ENOMEM));
		if (c->aenc) TRY(avcodec_parameters_from_context(c->aout->codecpar, c->aenc));
		else TRY(avcodec_parameters_copy(c->aout->codecpar, c->ain->codecpar));
		c->aout->codecpar->codec_tag = 0;
	}
	if (c->j->fragments) {
		// A header without packets, then a fragment each second, each with its own time
		av_dict_set(&opts, "movflags", "empty_moov+default_base_moof+frag_discont", 0);
		av_dict_set(&opts, "frag_duration", "1000000", 0);
		av_dict_set(&opts, "use_editlist", "0", 0);
	} else av_dict_set(&opts, "mpegts_copyts", "1", 0);
	TRY(avformat_write_header(c->out, &opts));
	avio_flush(c->out->pb); // what comes before the first cut is the header
end:
	av_free(buf);
	av_dict_free(&opts);
	return ret;
}

static void free_conv(conv *c)
{
	for (queue *q = &c->v; q; q = q == &c->v ? &c->a : NULL) {
		AVPacket *p;
		while (q->pkts && av_fifo_read(q->pkts, &p, 1) >= 0) av_packet_free(&p);
		av_fifo_freep2(&q->pkts);
	}
	for (int i = 0; i < TC_STREAMS; i++) avcodec_free_context(&c->subs[i]);
	avcodec_free_context(&c->adec);
	avcodec_free_context(&c->aenc);
	avcodec_free_context(&c->vdec);
	avcodec_free_context(&c->venc);
	av_audio_fifo_free(c->fifo);
	swr_free(&c->swr);
	av_frame_free(&c->swr_in);
	av_frame_free(&c->shape);
	avfilter_graph_free(&c->graph);
	if (c->out) {
		if (c->out->pb) av_freep(&c->out->pb->buffer);
		avio_context_free(&c->out->pb);
		avformat_free_context(c->out);
	}
}

/* trying the graphics card */

enum { TRIAL = 8 }; // pictures

// convert_some returns the pictures that a player would see of some packets. Tone mapping is left out: it would hide wrong blacks.
static int convert_some(tc_job *job, int parts, AVPacket **pkts, int n, AVFrame **frames)
{
	int ret, count = 0;
	tc_job j = *job;
	conv c = {.j = &j, .vin = j.film->streams[j.video], .from = INT64_MIN / 2, .next_key = j.nb_cuts, .allowed = parts, .trial = 1};
	const AVCodec *d = avcodec_find_decoder(AV_CODEC_ID_H264);
	AVCodecContext *dec = avcodec_alloc_context3(d);
	AVPacket *pkt = av_packet_alloc();
	c.v.pkts = av_fifo_alloc2(TRIAL, sizeof(AVPacket *), AV_FIFO_FLAG_AUTO_GROW);
	if (!dec || !pkt || !c.v.pkts) TRY(AVERROR(ENOMEM));
	TRY(avcodec_open2(dec, d, NULL));
	TRY(open_video(&c));
	for (int i = 0; i < n; i++) TRY(decode_video(&c, pkts[i]));
	TRY(finish_video(&c));
	for (int more = 1; more && count < TRIAL;) {
		AVPacket *p = NULL;
		more = av_fifo_read(c.v.pkts, &p, 1) >= 0;
		TRY(avcodec_send_packet(dec, p));
		av_packet_free(&p);
		while (count < TRIAL && (frames[count] || (frames[count] = av_frame_alloc())) && avcodec_receive_frame(dec, frames[count]) >= 0) count++;
	}
	ret = count;
end:
	av_packet_free(&pkt);
	avcodec_free_context(&dec);
	free_conv(&c);
	return ret;
}

// same tells whether two pictures differ by no more than another encoder and another way to shrink them make of it.
static int same(const AVFrame *a, const AVFrame *b)
{
	if (a->width != b->width || a->height != b->height || a->format != b->format) return 0;
	for (int plane = 0; plane < 3; plane++) {
		int w = plane ? a->width / 2 : a->width, h = plane ? a->height / 2 : a->height;
		int64_t sum = 0;
		for (int y = 0; y < h; y++)
			for (int x = 0; x < w; x++) sum += abs(a->data[plane][y * a->linesize[plane] + x] - b->data[plane][y * b->linesize[plane] + x]);
		if (sum > 6LL * w * h) return 0;
	}
	return 1;
}

// try_card returns the parts of the card whose pictures are the processor's too. A driver can give wrong ones without an error.
// shortcut: a film that begins black shows only a wrong black, compare later pictures too when a driver needs it
static int try_card(conv *c, int possible)
{
	static const int ways[] = {TC_DECODES | TC_ENCODES, TC_DECODES, TC_ENCODES};
	int ret, n = 0, right = 0, parts = 0;
	AVPacket *pkts[2 * TRIAL] = {0}, *pkt = av_packet_alloc();
	AVFrame *good[TRIAL] = {0}, *tried[TRIAL] = {0};
	if (!pkt) TRY(AVERROR(ENOMEM));
	TRY(seek_all(c));
	c->j->fresh = 0;
	while (n < 2 * TRIAL && (ret = av_read_frame(c->j->film, pkt)) >= 0) {
		if (c->j->film->streams[pkt->stream_index] == c->vin) {
			av_packet_rescale_ts(pkt, c->vin->time_base, ts_base);
			if (!(pkts[n++] = av_packet_clone(pkt))) TRY(AVERROR(ENOMEM));
		}
		av_packet_unref(pkt);
	}
	if (ret == AVERROR_EXIT || goStopped(c->run)) TRY(AVERROR_EXIT);
	TRY(right = convert_some(c->j, 0, pkts, n, good));
	for (int i = 0; !parts && right && i < FF_ARRAY_ELEMS(ways); i++) {
		if (ways[i] & ~possible) continue;
		int ok = convert_some(c->j, ways[i], pkts, n, tried) == right;
		for (int k = 0; k < right; k++) ok = ok && same(good[k], tried[k]);
		for (int k = 0; k < TRIAL; k++) av_frame_free(&tried[k]);
		if (ok) parts = ways[i];
	}
	ret = parts;
end:
	c->j->card_failed = 0; // that was only the trial
	for (int i = 0; i < 2 * TRIAL; i++) av_packet_free(&pkts[i]);
	for (int i = 0; i < TRIAL; i++) av_frame_free(&good[i]);
	av_packet_free(&pkt);
	return ret;
}

// choose_card finds what the card may do for this film, and tries it with the first one of its kind.
static int choose_card(conv *c)
{
	int ret, id = c->vin->codecpar->codec_id, kind = 0, possible = TC_ENCODES;
	tc_card *card = c->j->card;
	const AVPixFmtDescriptor *d = av_pix_fmt_desc_get(c->vin->codecpar->format);
	if (id == AV_CODEC_ID_HEVC || id == AV_CODEC_ID_VP9) { // the others are cheap to decode, or no card knows them
		kind = 1 + (id == AV_CODEC_ID_VP9) + 2 * (d && d->comp[0].depth > 8);
		possible |= TC_DECODES;
	}
	possible &= ~card->failed;
	if (!card->tried[kind]) {
		TRY(try_card(c, possible));
		goTried(possible, ret);
		card->tried[kind] = ret + 1;
	}
	c->allowed = (card->tried[kind] - 1) & possible;
	ret = 0;
end:
	return ret;
}

int tc_convert(tc_job *j, uintptr_t run)
{
	int ret = 0;
	AVFormatContext *sound = j->sound ? j->sound : j->film;
	conv c = {.j = j, .run = run, .next = j->first + 1, .next_key = j->first + 1, .sound_time = -1, .level = j->level};
	if (j->video >= j->film->nb_streams || j->audio >= (int)sound->nb_streams) return AVERROR_STREAM_NOT_FOUND; // the file has changed
	AVPacket *pkt = av_packet_alloc();
	c.vin = j->film->streams[j->video];
	c.ain = j->audio >= 0 ? sound->streams[j->audio] : NULL;
	j->film->pb->error = sound->pb->error = 0; // the previous run was stopped
	c.a.eof = !c.ain;
	c.v.last = c.a.last = AV_NOPTS_VALUE;
	c.from = j->first ? cut_time(&c, j->first) : INT64_MIN / 2;
	c.v.pkts = av_fifo_alloc2(256, sizeof(AVPacket *), AV_FIFO_FLAG_AUTO_GROW);
	c.a.pkts = av_fifo_alloc2(256, sizeof(AVPacket *), AV_FIFO_FLAG_AUTO_GROW);
	if (!pkt || !c.v.pkts || !c.a.pkts) TRY(AVERROR(ENOMEM));

	if (c.ain && j->audio_encoder) TRY(open_audio(&c));
	if (j->encode_video && j->card) TRY(choose_card(&c));
	if (j->encode_video) TRY(open_video(&c));
	for (int i = 0; i < FFMIN(j->film->nb_streams, TC_STREAMS); i++) {
		AVStream *st = j->film->streams[i];
		const AVCodecDescriptor *desc = avcodec_descriptor_get(st->codecpar->codec_id);
		const AVCodec *d = desc && desc->props & AV_CODEC_PROP_TEXT_SUB ? avcodec_find_decoder(st->codecpar->codec_id) : NULL;
		if (d && (c.subs[i] = avcodec_alloc_context3(d))) {
			c.subs[i]->pkt_timebase = st->time_base;
			if (avcodec_parameters_to_context(c.subs[i], st->codecpar) < 0 || avcodec_open2(c.subs[i], d, NULL) < 0) avcodec_free_context(&c.subs[i]);
		}
		st->discard = st == c.vin || st == c.ain || c.subs[i] ? AVDISCARD_DEFAULT : AVDISCARD_ALL;
	}
	TRY(open_output(&c));
	TRY(seek_all(&c));
	TRY(make_cut(&c, j->first));

	for (;;) {
		AVPacket *v = head(&c.v), *a = head(&c.a);
		if (goStopped(run)) TRY(AVERROR_EXIT);
		// The next packet is known when both queues have one. One stream can end or pause in the middle of a film
		if ((!v && !c.v.eof && (j->sound || span(&c.a) < MAX_AHEAD || a->pts >= cut_time(&c, c.next))) ||
		    (!a && !c.a.eof && (j->sound || span(&c.v) < MAX_AHEAD))) {
			TRY(read_packet(&c, !v && !c.v.eof ? j->film : sound, pkt));
			continue;
		}
		if (!v && !a) break;
		int cut = v && is_cut(&c, v, c.next);
		if (a && (!v || (a->pts < cut_time(&c, c.next) && (cut || a->pts < v->dts)))) {
			TRY(write_head(&c, &c.a, c.aout));
			continue;
		}
		if (cut) {
			int64_t t = FFMAX(v->pts, v->dts) + TS / 1000;
			for (; t >= cut_time(&c, c.next); c.next++) TRY(make_cut(&c, c.next));
		}
		TRY(write_head(&c, &c.v, c.vout));
	}
	TRY(make_cut(&c, j->nb_cuts));
end:
	free_conv(&c);
	av_packet_free(&pkt);
	return ret;
}
