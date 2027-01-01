// Opens files through Go readers, tells what is in them, and reads text subtitles.
#include "_cgo_export.h"

#include <libavcodec/avcodec.h>
#include <libavutil/avstring.h>
#include <libavutil/dovi_meta.h>
#include <libavutil/pixdesc.h>

static int read_cb(void *src, uint8_t *buf, int n) { return goRead((uintptr_t)src, buf, n); }
static int64_t seek_cb(void *src, int64_t off, int whence) { return goSeek((uintptr_t)src, off, whence); }

static void log_cb(void *ctx, int level, const char *format, va_list args)
{
	char line[512];
	int prefix = 1;
	if (level > av_log_get_level()) return;
	av_log_format_line2(ctx, level, format, args, line, sizeof(line), &prefix);
	goLog(line);
}

void tc_init(void)
{
	av_log_set_level(AV_LOG_FATAL); // damaged files make many errors that do not matter
	av_log_set_callback(log_cb);
}

int tc_open(AVFormatContext **in, uintptr_t src)
{
	int ret;
	uint8_t *buf = av_malloc(1 << 16);
	AVIOContext *pb = buf ? avio_alloc_context(buf, 1 << 16, 0, (void *)src, read_cb, NULL, seek_cb) : NULL;
	*in = avformat_alloc_context();
	if (!pb || !*in) {
		av_free(buf);
		av_freep(&pb);
		avformat_free_context(*in);
		*in = NULL;
		return AVERROR(ENOMEM);
	}
	(*in)->pb = pb;
	(*in)->flags |= AVFMT_FLAG_CUSTOM_IO;
	if ((ret = avformat_open_input(in, NULL, NULL, NULL)) < 0) { // frees *in, but not pb
		av_freep(&pb->buffer);
		avio_context_free(&pb);
		return ret;
	}
	if (!strcmp((*in)->iformat->name, "avi")) (*in)->flags |= AVFMT_FLAG_GENPTS; // it has decode times only
	ret = avformat_find_stream_info(*in, NULL);
	if (ret >= 0) ret = (*in)->pb->error; // reading was stopped or failed, and streams may be missing: FFmpeg does not tell
	if (ret < 0) tc_close(in);
	return ret;
}

void tc_close(AVFormatContext **in)
{
	if (!*in) return;
	AVIOContext *pb = (*in)->pb;
	avformat_close_input(in);
	av_freep(&pb->buffer);
	avio_context_free(&pb);
}

// Our names are FFmpeg's, except where a player can play one kind of a codec and not another.
static void codec_name(AVStream *st, char *name, int size)
{
	AVCodecParameters *p = st->codecpar;
	const AVPixFmtDescriptor *d = p->codec_type == AVMEDIA_TYPE_VIDEO ? av_pix_fmt_desc_get(p->format) : NULL;
	const AVPacketSideData *sd = av_packet_side_data_get(p->coded_side_data, p->nb_coded_side_data, AV_PKT_DATA_DOVI_CONF);
	const char *base = avcodec_get_name(p->codec_id);
	if (av_strstart(base, "pcm_", NULL)) base = "pcm";
	switch (p->codec_id) {
	case AV_CODEC_ID_AAC_LATM: base = "aac_latm"; break; // no device takes it as "aac" outside of MPEG-TS
	case AV_CODEC_ID_MPEG2VIDEO: base = "mpeg2"; break;
	default: break;
	}
	av_strlcpy(name, base, size);
	if (!d || (p->codec_id != AV_CODEC_ID_H264 && p->codec_id != AV_CODEC_ID_HEVC)) return;
	if (sd && ((const AVDOVIDecoderConfigurationRecord *)sd->data)->dv_profile == 5) av_strlcpy(name, "dv5", size);
	else if (d->log2_chroma_w != 1 || d->log2_chroma_h != 1 || d->comp[0].depth > 10) av_strlcat(name, "_pro", size); // 4:2:2, 4:4:4, 12-bit
	else if (d->comp[0].depth > 8) av_strlcat(name, "_10", size);
}

static const char *hdr_name(AVStream *st)
{
	AVCodecParameters *p = st->codecpar;
	if (av_packet_side_data_get(p->coded_side_data, p->nb_coded_side_data, AV_PKT_DATA_DOVI_CONF)) return "dolby_vision";
	if (p->color_trc == AVCOL_TRC_SMPTE2084) return "hdr10";
	if (p->color_trc == AVCOL_TRC_ARIB_STD_B67) return "hlg";
	return "none";
}

int tc_probe(AVFormatContext *in, tc_media *m)
{
	int video = av_find_best_stream(in, AVMEDIA_TYPE_VIDEO, -1, -1, NULL, 0);
	av_strlcpy(m->format, in->iformat->name, sizeof(m->format));
	m->duration = in->duration > 0 ? in->duration / (double)AV_TIME_BASE : 0;
	for (int i = 0; i < in->nb_streams && m->nb_streams < TC_STREAMS; i++) {
		AVStream *st = in->streams[i];
		tc_stream *s = &m->streams[m->nb_streams];
		const AVCodecDescriptor *desc = avcodec_descriptor_get(st->codecpar->codec_id);
		const AVDictionaryEntry *e;
		switch (st->codecpar->codec_type) {
		case AVMEDIA_TYPE_VIDEO: s->kind = i == video ? 'v' : 0; break; // others are covers
		case AVMEDIA_TYPE_AUDIO: s->kind = 'a'; break;
		case AVMEDIA_TYPE_SUBTITLE: s->kind = desc && desc->props & AV_CODEC_PROP_TEXT_SUB && avcodec_find_decoder(st->codecpar->codec_id) ? 's' : 0; break;
		default: break;
		}
		if (!s->kind) continue;
		s->index = i;
		s->is_default = !!(st->disposition & AV_DISPOSITION_DEFAULT);
		s->channels = st->codecpar->ch_layout.nb_channels;
		s->width = st->codecpar->width;
		s->height = st->codecpar->height;
		codec_name(st, s->codec, sizeof(s->codec));
		av_strlcpy(s->hdr, hdr_name(st), sizeof(s->hdr));
		if ((e = av_dict_get(st->metadata, "language", NULL, 0))) av_strlcpy(s->language, e->value, sizeof(s->language));
		if ((e = av_dict_get(st->metadata, "title", NULL, 0))) av_strlcpy(s->title, e->value, sizeof(s->title));
		m->nb_streams++;
	}
	if (video < 0) return 0;

	AVStream *st = in->streams[video];
	if (av_strstart(in->iformat->name, "matroska", NULL)) av_seek_frame(in, video, 1, AVSEEK_FLAG_BACKWARD); // reads the index
	else if (!av_strstart(in->iformat->name, "mov", NULL)) return 0;
	int n = avformat_index_get_entries_count(st);
	if (n > 0 && !(m->keys = malloc(n * sizeof(*m->keys)))) return AVERROR(ENOMEM);
	for (int i = 0; i < n; i++) {
		const AVIndexEntry *e = avformat_index_get_entry(st, i);
		if (e->flags & AVINDEX_KEYFRAME) m->keys[m->nb_keys++] = e->timestamp * av_q2d(st->time_base);
	}
	return 0;
}

int tc_subtitles(AVFormatContext *in, uintptr_t run)
{
	int ret, stream = 0;
	AVPacket *pkt = av_packet_alloc();
	AVCodecContext *dec = avcodec_alloc_context3(NULL);
	if (!pkt || !dec) ret = AVERROR(ENOMEM);
	else if (!in->nb_streams) ret = AVERROR_STREAM_NOT_FOUND;
	else if ((ret = avcodec_parameters_to_context(dec, in->streams[stream]->codecpar)) >= 0) {
		dec->pkt_timebase = in->streams[stream]->time_base;
		ret = avcodec_open2(dec, avcodec_find_decoder(dec->codec_id), NULL);
	}
	while (ret >= 0 && (ret = av_read_frame(in, pkt)) >= 0) {
		if (pkt->stream_index == stream) tc_lines(dec, pkt, stream, 0, run);
		av_packet_unref(pkt);
	}
	av_packet_free(&pkt);
	avcodec_free_context(&dec);
	return ret == AVERROR_EOF ? 0 : ret;
}

// tc_lines gives the text of a subtitle packet to Go. Packets that cannot be read are skipped.
void tc_lines(AVCodecContext *dec, AVPacket *pkt, int stream, double start, uintptr_t run)
{
	AVSubtitle sub;
	int got = 0;
	if (pkt->pts == AV_NOPTS_VALUE || avcodec_decode_subtitle2(dec, &sub, &got, pkt) < 0 || !got) return;
	double t = pkt->pts * av_q2d(dec->pkt_timebase) - start, len = pkt->duration * av_q2d(dec->pkt_timebase);
	if (len <= 0 && sub.end_display_time != UINT32_MAX) len = sub.end_display_time / 1000.0;
	for (unsigned i = 0; i < sub.num_rects; i++)
		if (sub.rects[i]->ass) goLine(run, stream, t, t + (len > 0 ? len : 5), sub.rects[i]->ass);
	avsubtitle_free(&sub);
}
