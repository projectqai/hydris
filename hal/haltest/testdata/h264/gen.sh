#!/bin/sh
# Makes the H264 test clips and their reference decodes (ffmpeg, libx264).
# Synthetic pictures (testsrc2), BT.601 full range, an access unit
# delimiter before each access unit. The .md5 files list each picture's
# MD5 (Y, Cb, Cr planes packed, in display order), as ffmpeg decodes it.
set -e
cd "$(dirname "$0")"
clip() {
	name=$1 size=$2; shift 2
	ffmpeg -loglevel error -y -f lavfi -i "testsrc2=size=$size:rate=30" -frames:v 20 \
		-pix_fmt yuvj420p -color_range pc -colorspace smpte170m -color_primaries bt709 -color_trc bt709 \
		-c:v libx264 "$@" -bsf:v h264_metadata=aud=insert "$name.h264"
	ffmpeg -loglevel error -y -i "$name.h264" -f framemd5 -pix_fmt yuvj420p - | grep -v '^#' | awk -F', *' '{print $6}' > "$name.md5"
}
clip cbp 640x360 -profile:v baseline -x264-params keyint=10:min-keyint=10:scenecut=0
clip main 640x360 -profile:v main -x264-params keyint=10:min-keyint=10:scenecut=0:bframes=0:ref=3
clip highb 640x360 -profile:v high -x264-params keyint=10:min-keyint=10:scenecut=0:bframes=2:b-pyramid=none:ref=3
clip slices 640x360 -profile:v high -x264-params keyint=10:min-keyint=10:scenecut=0:bframes=0:slices=4
clip small 352x288 -profile:v baseline -x264-params keyint=10:min-keyint=10:scenecut=0
