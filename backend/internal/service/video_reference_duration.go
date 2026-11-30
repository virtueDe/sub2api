package service

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const maxReferenceVideoMilliseconds = 10 * 60 * 1000

var errReferenceVideoDuration = errors.New("reference video must be an MP4 or MOV with a readable video track and sample timing")

// mp4ReferenceDuration uses the video samples' timing. Movie-level duration
// can include audio, empty edits or other tracks that should not be billed.
func mp4ReferenceDuration(data []byte) (int64, error) {
	var movie []byte
	var mediaBytes int64
	var fileType bool
	err := walkReferenceVideoBoxes(data, func(kind string, box []byte) error {
		switch kind {
		case "ftyp":
			fileType = len(box) >= 8
		case "moov":
			if movie != nil {
				return errReferenceVideoDuration
			}
			movie = box
		case "mdat":
			mediaBytes += int64(len(box))
		case "moof":
			return errReferenceVideoDuration
		}
		return nil
	})
	if err != nil || !fileType || movie == nil || mediaBytes == 0 {
		return 0, errReferenceVideoDuration
	}
	var duration int64
	err = walkReferenceVideoBoxes(movie, func(kind string, box []byte) error {
		if kind != "trak" {
			return nil
		}
		trackDuration, err := referenceVideoTrackDuration(box, mediaBytes)
		if trackDuration > duration {
			duration = trackDuration
		}
		return err
	})
	if err != nil || duration == 0 {
		return 0, errReferenceVideoDuration
	}
	return duration, nil
}

func walkReferenceVideoBoxes(data []byte, visit func(string, []byte) error) error {
	for len(data) >= 8 {
		size := uint64(binary.BigEndian.Uint32(data))
		header := uint64(8)
		switch size {
		case 0:
			size = uint64(len(data))
		case 1:
			if len(data) < 16 {
				return errReferenceVideoDuration
			}
			size = binary.BigEndian.Uint64(data[8:])
			header = 16
		}
		if size < header || size > uint64(len(data)) {
			return errReferenceVideoDuration
		}
		if err := visit(string(data[4:8]), data[header:size]); err != nil {
			return err
		}
		data = data[size:]
	}
	if len(data) != 0 {
		return errReferenceVideoDuration
	}
	return nil
}

func referenceVideoBox(data []byte, wanted string) ([]byte, error) {
	var value []byte
	err := walkReferenceVideoBoxes(data, func(kind string, box []byte) error {
		if kind == wanted {
			if value != nil {
				return errReferenceVideoDuration
			}
			value = box
		}
		return nil
	})
	return value, err
}

func referenceVideoTrackDuration(track []byte, mediaBytes int64) (int64, error) {
	media, err := referenceVideoBox(track, "mdia")
	if err != nil || media == nil {
		return 0, errReferenceVideoDuration
	}
	handler, err := referenceVideoBox(media, "hdlr")
	if err != nil || len(handler) < 12 {
		return 0, errReferenceVideoDuration
	}
	if string(handler[8:12]) != "vide" {
		return 0, nil
	}
	header, err := referenceVideoBox(media, "mdhd")
	if err != nil || len(header) < 24 {
		return 0, errReferenceVideoDuration
	}
	var timescale uint64
	switch header[0] {
	case 0:
		timescale = uint64(binary.BigEndian.Uint32(header[12:16]))
	case 1:
		if len(header) < 36 {
			return 0, errReferenceVideoDuration
		}
		timescale = uint64(binary.BigEndian.Uint32(header[20:24]))
	default:
		return 0, errReferenceVideoDuration
	}
	mediaInfo, err := referenceVideoBox(media, "minf")
	if err != nil {
		return 0, err
	}
	samples, err := referenceVideoBox(mediaInfo, "stbl")
	if err != nil {
		return 0, err
	}
	timing, err := referenceVideoBox(samples, "stts")
	if err != nil || len(timing) < 8 || timing[0] != 0 || timescale == 0 {
		return 0, errReferenceVideoDuration
	}
	entries := uint64(binary.BigEndian.Uint32(timing[4:8]))
	if entries == 0 || entries*8 != uint64(len(timing)-8) {
		return 0, errReferenceVideoDuration
	}
	var ticks, sampleCount uint64
	// Per-track caps also bound arithmetic before accumulating the timing table.
	maxTicks := timescale * (maxReferenceVideoMilliseconds / 1000)
	for i := 8; i < len(timing); i += 8 {
		count := uint64(binary.BigEndian.Uint32(timing[i : i+4]))
		delta := uint64(binary.BigEndian.Uint32(timing[i+4 : i+8]))
		sampleCount += count
		if count == 0 || delta == 0 || sampleCount > uint64(mediaBytes) || count*delta > maxTicks-ticks {
			return 0, errReferenceVideoDuration
		}
		ticks += count * delta
	}
	sizes, err := referenceVideoBox(samples, "stsz")
	if err != nil || len(sizes) < 12 || uint64(binary.BigEndian.Uint32(sizes[8:12])) != sampleCount {
		return 0, errReferenceVideoDuration
	}
	sampleSize := uint64(binary.BigEndian.Uint32(sizes[4:8]))
	bytes := sampleSize * sampleCount
	if sampleSize == 0 {
		if uint64(len(sizes)-12) != sampleCount*4 {
			return 0, errReferenceVideoDuration
		}
		for i := 12; i < len(sizes); i += 4 {
			bytes += uint64(binary.BigEndian.Uint32(sizes[i : i+4]))
		}
	}
	if bytes == 0 || bytes > uint64(mediaBytes) {
		return 0, fmt.Errorf("%w: invalid sample sizes", errReferenceVideoDuration)
	}
	return int64((ticks*1000 + timescale - 1) / timescale), nil
}
