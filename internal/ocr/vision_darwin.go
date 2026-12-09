//go:build darwin

package ocr

import (
	"fmt"
	"image"
	"runtime"
	"slices"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// OCR with Apple's Vision framework, called through purego so the build
// stays free of cgo.

type cgPoint struct{ X, Y float64 }
type cgSize struct{ W, H float64 }
type cgRect struct {
	Origin cgPoint
	Size   cgSize
}

var vision struct {
	once sync.Once
	err  error

	poolPush func() uintptr
	poolPop  func(uintptr)

	nsData, nsDict, nsArray, nsString, handler, request objc.Class

	alloc, init, release, dataWithBytes, dictionary, array, addObject,
	stringWithUTF8, initWithData, setLevel, setCorrection, setLanguages,
	supportedLanguages, setAutoLanguage, perform, results, count,
	objectAtIndex, topCandidates, str, utf8, confidence, boundingBox,
	respondsTo objc.SEL
}

func loadVision() error {
	vision.once.Do(func() {
		for _, lib := range []string{
			"/System/Library/Frameworks/Foundation.framework/Foundation",
			"/System/Library/Frameworks/Vision.framework/Vision",
		} {
			if _, err := purego.Dlopen(lib, purego.RTLD_NOW|purego.RTLD_GLOBAL); err != nil {
				vision.err = fmt.Errorf("load %s: %w", lib, err)
				return
			}
		}
		objcLib, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			vision.err = err
			return
		}
		purego.RegisterLibFunc(&vision.poolPush, objcLib, "objc_autoreleasePoolPush")
		purego.RegisterLibFunc(&vision.poolPop, objcLib, "objc_autoreleasePoolPop")
		v := &vision
		v.nsData = objc.GetClass("NSData")
		v.nsDict = objc.GetClass("NSDictionary")
		v.nsArray = objc.GetClass("NSMutableArray")
		v.nsString = objc.GetClass("NSString")
		v.handler = objc.GetClass("VNImageRequestHandler")
		v.request = objc.GetClass("VNRecognizeTextRequest")
		if v.handler == 0 || v.request == 0 {
			vision.err = fmt.Errorf("Vision text recognition is not available")
			return
		}
		v.alloc = objc.RegisterName("alloc")
		v.init = objc.RegisterName("init")
		v.release = objc.RegisterName("release")
		v.dataWithBytes = objc.RegisterName("dataWithBytes:length:")
		v.dictionary = objc.RegisterName("dictionary")
		v.array = objc.RegisterName("array")
		v.addObject = objc.RegisterName("addObject:")
		v.stringWithUTF8 = objc.RegisterName("stringWithUTF8String:")
		v.initWithData = objc.RegisterName("initWithData:options:")
		v.setLevel = objc.RegisterName("setRecognitionLevel:")
		v.setCorrection = objc.RegisterName("setUsesLanguageCorrection:")
		v.setLanguages = objc.RegisterName("setRecognitionLanguages:")
		v.supportedLanguages = objc.RegisterName("supportedRecognitionLanguagesAndReturnError:")
		v.setAutoLanguage = objc.RegisterName("setAutomaticallyDetectsLanguage:")
		v.perform = objc.RegisterName("performRequests:error:")
		v.results = objc.RegisterName("results")
		v.count = objc.RegisterName("count")
		v.objectAtIndex = objc.RegisterName("objectAtIndex:")
		v.topCandidates = objc.RegisterName("topCandidates:")
		v.str = objc.RegisterName("string")
		v.utf8 = objc.RegisterName("UTF8String")
		v.confidence = objc.RegisterName("confidence")
		v.boundingBox = objc.RegisterName("boundingBox")
		v.respondsTo = objc.RegisterName("respondsToSelector:")
	})
	return vision.err
}

// goString copies a NUL-terminated C string.
func goString(p uintptr) string {
	if p == 0 {
		return ""
	}
	// Reinterpret rather than convert, so vet sees no uintptr arithmetic.
	ptr := *(*unsafe.Pointer)(unsafe.Pointer(&p))
	var n int
	for *(*byte)(unsafe.Add(ptr, n)) != 0 {
		n++
	}
	return string(unsafe.Slice((*byte)(ptr), n))
}

// nsStrings reads an NSArray of NSString.
func nsStrings(a objc.ID) []string {
	if a == 0 {
		return nil
	}
	v := &vision
	n := objc.Send[uint64](a, v.count)
	out := make([]string, 0, n)
	for i := uint64(0); i < n; i++ {
		s := a.Send(v.objectAtIndex, i)
		out = append(out, goString(objc.Send[uintptr](s, v.utf8)))
	}
	return out
}

func supported() error { return loadVision() }

// visionReads holds what readableLanguages found, for each recognition
// level (0 accurate, 1 fast).
var visionReads [2]struct {
	once  sync.Once
	langs []string
}

// readableLanguages returns the languages Vision on this Mac reads at a
// recognition level (0 accurate, 1 fast) with its default revision, the
// way recognize sets up its requests, in Vision's own tags: asked once per
// process for each level, nil when Vision cannot tell. Newer versions of
// macOS read more of them: the accurate recognizer lists 33 on macOS 27.2.
func readableLanguages(level uint64) []string {
	r := &visionReads[level]
	r.once.Do(func() {
		if loadVision() != nil {
			return
		}
		// The list is autoreleased, and autorelease pools belong to a thread.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		v := &vision
		pool := v.poolPush()
		defer v.poolPop(pool)
		req := objc.ID(v.request).Send(v.alloc).Send(v.init)
		defer req.Send(v.release)
		req.Send(v.setLevel, level)
		if objc.Send[bool](req, v.respondsTo, v.supportedLanguages) {
			r.langs = nsStrings(req.Send(v.supportedLanguages, uintptr(0)))
		}
	})
	return r.langs
}

// keepReadable returns the languages of langs that Vision lists in
// readable, in langs' order: the ones recognize hands Vision. On macOS 27.2
// Vision skips a language it does not read and reads with the next one,
// and with none it reads in its default, English; older versions of macOS
// read fewer languages, and how they take one they lack was not tried, so
// Vision gets none (a phone in Polish or Thai asks for one). When readable
// is empty, as when Vision cannot tell, langs stay as they are; when
// Vision reads none of them, the result is empty, and Vision reads in its
// default.
func keepReadable(langs, readable []string) []string {
	if len(readable) == 0 {
		return langs
	}
	var out []string
	for _, l := range langs {
		if slices.Contains(readable, l) {
			out = append(out, l)
		}
	}
	return out
}

// recognizeImage hands Vision the picture as an uncompressed BMP, which
// costs far less to make than a PNG or JPEG and to read back.
func recognizeImage(img image.Image, opt Options) ([]Line, error) {
	if img == nil || img.Bounds().Empty() {
		return nil, fmt.Errorf("ocr: empty image")
	}
	return recognize(encodeBMP(img), opt)
}

// recognize runs Vision's text recognizer on an encoded image (PNG, JPEG
// or BMP) and returns the lines it read, with boxes normalized to 0..1
// from the top-left corner.
func recognize(img []byte, opt Options) ([]Line, error) {
	if err := loadVision(); err != nil {
		return nil, err
	}
	if len(img) == 0 {
		return nil, fmt.Errorf("ocr: empty image")
	}
	// Autorelease pools belong to a thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	v := &vision
	pool := v.poolPush()
	defer v.poolPop(pool)

	data := objc.ID(v.nsData).Send(v.dataWithBytes, unsafe.Pointer(&img[0]), uint64(len(img)))
	runtime.KeepAlive(img)
	opts := objc.ID(v.nsDict).Send(v.dictionary)
	h := objc.ID(v.handler).Send(v.alloc).Send(v.initWithData, data, opts)
	if h == 0 {
		return nil, fmt.Errorf("ocr: cannot read the image")
	}
	defer h.Send(v.release)
	req := objc.ID(v.request).Send(v.alloc).Send(v.init)
	defer req.Send(v.release)
	level := uint64(0) // accurate
	if opt.Fast {
		level = 1
	}
	req.Send(v.setLevel, level)
	req.Send(v.setCorrection, !opt.Fast)
	if langs := keepReadable(opt.Languages, readableLanguages(level)); len(langs) > 0 {
		list := objc.ID(v.nsArray).Send(v.array)
		for _, l := range langs {
			list.Send(v.addObject, objc.ID(v.nsString).Send(v.stringWithUTF8, l))
		}
		req.Send(v.setLanguages, list)
	}
	if opt.AutoLanguage && objc.Send[bool](req, v.respondsTo, v.setAutoLanguage) {
		req.Send(v.setAutoLanguage, true)
	}
	reqs := objc.ID(v.nsArray).Send(v.array)
	reqs.Send(v.addObject, req)
	if ok := objc.Send[bool](h, v.perform, reqs, uintptr(0)); !ok {
		return nil, fmt.Errorf("ocr: Vision failed to recognize text")
	}
	res := req.Send(v.results)
	if res == 0 {
		return nil, nil
	}
	n := objc.Send[uint64](res, v.count)
	out := make([]Line, 0, n)
	for i := uint64(0); i < n; i++ {
		obs := res.Send(v.objectAtIndex, i)
		cands := obs.Send(v.topCandidates, uint64(1))
		if cands == 0 || objc.Send[uint64](cands, v.count) == 0 {
			continue
		}
		top := cands.Send(v.objectAtIndex, uint64(0))
		text := goString(objc.Send[uintptr](top.Send(v.str), v.utf8))
		conf := objc.Send[float32](top, v.confidence)
		bb := objc.Send[cgRect](obs, v.boundingBox)
		out = append(out, Line{
			Text:       text,
			Confidence: conf,
			// Vision's origin is the bottom-left corner.
			X: bb.Origin.X, Y: 1 - bb.Origin.Y - bb.Size.H, W: bb.Size.W, H: bb.Size.H,
		})
	}
	return out, nil
}
