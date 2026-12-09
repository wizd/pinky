package video

import (
	"errors"
	"fmt"
	"unsafe"
)

// Luma calls fn with the luma plane of the last picture Receive returned,
// where the CPU reads it without a copy of the picture: a hardware
// decoder's picture mapped where the platform can (VideoToolbox), else
// copied from the GPU as Convert does. plane holds height rows of width
// samples, a byte each, stride bytes apart, and is valid only during the
// call; fullRange tells that the samples take all of 0 to 255 rather than
// video's 16 to 235. A picture of more than 8 bits a sample is an error.
//
// It is for a caller that only looks at the picture, as to tell whether it
// changed (internal/driver/ios's settling): for a phone's screen it costs
// a fraction of what ConvertYUV's copy of all three planes does.
func (d *Decoder) Luma(fn func(plane []byte, stride, width, height int, fullRange bool)) error {
	if !d.have {
		return errors.New("video: no picture")
	}
	l := d.l
	src, err := d.onCPU(d.frame)
	if err != nil {
		return err
	}
	if src == d.sw {
		defer l.av_frame_unref(d.sw)
	}
	format := getInt32(src, frameFormat)
	if format != l.pixNV12 && format != l.pixYUV420P && format != l.pixYUVJ420P {
		return fmt.Errorf("video: no 8-bit luma in pixel format %d", format)
	}
	w, h := int(getInt32(src, frameWidth)), int(getInt32(src, frameHeight))
	p := ptrAt(src, frameData)
	stride := int(getInt32(src, frameLinesize))
	if p == nil || w <= 0 || h <= 0 || stride < w {
		return fmt.Errorf("video: luma of a %dx%d picture in rows of %d bytes", w, h, stride)
	}
	full := getInt32(src, frameColorRange) == avColorRangeJPEG || format == l.pixYUVJ420P
	fn(unsafe.Slice((*byte)(p), stride*(h-1)+w), stride, w, h, full)
	return nil
}
