#pragma once
#include <libavcodec/avcodec.h>
#include <libavformat/avformat.h>
#include <stdint.h>

#define TC_STREAMS 64

typedef struct {
	int index, is_default, channels, width, height;
	char kind; // v, a or s (text subtitles)
	char codec[32], language[16], title[128], hdr[16];
} tc_stream;

typedef struct {
	char format[64];
	double duration;
	int nb_streams, nb_keys;
	tc_stream streams[TC_STREAMS];
	double *keys; // times of the keyframes, when the container has an index
} tc_media;

// Sizes and settings of the converted picture, see new_encoder
enum { TC_LEVELS = 3 };

// The graphics card. It is used where FFmpeg was built for it, each part only when its pictures are right and until it fails once.
enum { TC_DECODES = 1, TC_ENCODES = 2, TC_KINDS = 5 };

typedef struct {
	AVBufferRef *device;
	const char *name, *scale, *encoder; // scale and encoder are FFmpeg's names
	int format; // of the frames the encoder gets
	_Atomic int failed; // parts
	_Atomic int tried[TC_KINDS]; // the parts that are right for a kind of film, plus 1; 0 before it was tried
} tc_card;

typedef struct {
	AVFormatContext *film, *sound; // sound is NULL when the film's own audio is played
	int video, audio;              // stream indexes; audio is -1 for none
	int encode_video;
	const char *audio_encoder; // NULL copies
	int channels;
	const double *cuts; // where the segments begin
	int nb_cuts, first; // first is the segment to begin with
	int indexed;        // the cuts are keyframes of the container's index
	int fresh;          // the film was just opened, so it is at its start
	int level, threads;
	int fragments; // MP4 segments, MPEG-TS cannot carry AV1 and VP9
	tc_card *card; // NULL when the processor does everything
	int card_failed; // the part that made tc_convert fail, it can be called again
} tc_job;

// All return 0 or an AVERROR. src and run are handles that the Go callbacks get back.
int tc_open(AVFormatContext **in, uintptr_t src);
void tc_close(AVFormatContext **in);
int tc_probe(AVFormatContext *in, tc_media *m);
int tc_subtitles(AVFormatContext *in, int stream, uintptr_t run);
void tc_lines(AVCodecContext *dec, AVPacket *pkt, int stream, double start, uintptr_t run);
int tc_convert(tc_job *job, uintptr_t run);
void tc_init(void);
tc_card *tc_open_card(void);
void tc_card_failed(tc_card *card, int parts);
