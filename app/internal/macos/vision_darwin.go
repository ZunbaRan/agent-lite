//go:build darwin

package macos

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

var (
	visionOnce    sync.Once
	visionLoadErr error

	cfDataCreate                            func(alloc uintptr, bytes *byte, length int) uintptr
	cfURLCreateFromFileSystemRepresentation func(alloc uintptr, buffer *byte, bufLen int, isDirectory bool) uintptr
	cgImageSourceCreateWithData             func(data uintptr, options uintptr) uintptr
	cgImageSourceCreateWithURL              func(url uintptr, options uintptr) uintptr
	cgImageSourceCreateImageAtIndex         func(isrc uintptr, index uintptr, options uintptr) uintptr
)

var defaultVisionLangs = []string{"zh-Hans", "zh-Hant", "en-US"}

func loadVision() error {
	load()
	visionOnce.Do(func() {
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_GLOBAL)
		if err != nil {
			visionLoadErr = fmt.Errorf("macos: dlopen CoreFoundation: %w", err)
			return
		}
		imgIO, err := purego.Dlopen("/System/Library/Frameworks/ImageIO.framework/ImageIO", purego.RTLD_GLOBAL)
		if err != nil {
			visionLoadErr = fmt.Errorf("macos: dlopen ImageIO: %w", err)
			return
		}
		if _, err := purego.Dlopen("/System/Library/Frameworks/Vision.framework/Vision", purego.RTLD_GLOBAL); err != nil {
			visionLoadErr = fmt.Errorf("macos: dlopen Vision: %w", err)
			return
		}

		regOpt(&cfDataCreate, cf, "CFDataCreate")
		regOpt(&cfURLCreateFromFileSystemRepresentation, cf, "CFURLCreateFromFileSystemRepresentation")
		regOpt(&cgImageSourceCreateWithData, imgIO, "CGImageSourceCreateWithData")
		regOpt(&cgImageSourceCreateWithURL, imgIO, "CGImageSourceCreateWithURL")
		regOpt(&cgImageSourceCreateImageAtIndex, imgIO, "CGImageSourceCreateImageAtIndex")

		if cfDataCreate == nil || cgImageSourceCreateWithData == nil || cgImageSourceCreateImageAtIndex == nil {
			visionLoadErr = errors.New("macos: missing ImageIO/CoreFoundation symbols for Vision OCR")
		}
	})
	return visionLoadErr
}

// RecognizeImageText performs on-demand Apple Vision OCR on an image file path
// (PNG, JPEG, TIFF, HEIC, etc.) without touching NSImage or WindowServer.
func RecognizeImageText(imagePath string, langs []string) (string, error) {
	p := strings.TrimSpace(imagePath)
	if p == "" {
		return "", errors.New("macos: empty image path")
	}
	absPath, err := filepath.Abs(p)
	if err == nil {
		p = absPath
	}
	if _, err := os.Stat(p); err != nil {
		return "", err
	}
	if err := loadVision(); err != nil {
		return "", err
	}

	if cfURLCreateFromFileSystemRepresentation != nil && cgImageSourceCreateWithURL != nil {
		rawPath := []byte(p)
		cfURL := cfURLCreateFromFileSystemRepresentation(0, &rawPath[0], len(rawPath), false)
		runtime.KeepAlive(rawPath)
		if cfURL != 0 {
			defer cfRelease(cfURL)
			src := cgImageSourceCreateWithURL(cfURL, 0)
			if src != 0 {
				defer cfRelease(src)
				cgImg := cgImageSourceCreateImageAtIndex(src, 0, 0)
				if cgImg != 0 {
					defer cfRelease(cgImg)
					return recognizeCGImage(cgImg, langs)
				}
			}
		}
	}

	raw, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	return RecognizePNGBytes(raw, langs)
}

// RecognizePNGBytes performs on-demand Apple Vision OCR on raw image bytes
// (PNG or any format supported by ImageIO) using accurate recognition + language
// correction, returning lines sorted top-to-bottom.
func RecognizePNGBytes(raw []byte, langs []string) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("macos: empty image data")
	}
	if err := loadVision(); err != nil {
		return "", err
	}

	cfData := cfDataCreate(0, &raw[0], len(raw))
	runtime.KeepAlive(raw)
	if cfData == 0 {
		return "", errors.New("macos: CFDataCreate failed")
	}
	defer cfRelease(cfData)

	src := cgImageSourceCreateWithData(cfData, 0)
	if src == 0 {
		return "", errors.New("macos: CGImageSourceCreateWithData failed (invalid image bytes)")
	}
	defer cfRelease(src)

	cgImg := cgImageSourceCreateImageAtIndex(src, 0, 0)
	if cgImg == 0 {
		return "", errors.New("macos: CGImageSourceCreateImageAtIndex failed (corrupt or unsupported image)")
	}
	defer cfRelease(cgImg)

	return recognizeCGImage(cgImg, langs)
}

type visionLine struct {
	text string
	x, y float64
}

func normalizeVisionLangs(langs []string) []string {
	var cleaned []string
	for _, l := range langs {
		l = strings.TrimSpace(l)
		if l != "" {
			cleaned = append(cleaned, l)
		}
	}
	if len(cleaned) == 0 {
		return defaultVisionLangs
	}
	return cleaned
}

func sortVisionLinesTopToBottom(lines []visionLine) {
	slices.SortStableFunc(lines, func(a, b visionLine) int {
		// Vision boundingBox origin is bottom-left in normalized [0,1] space,
		// so higher Y is closer to the top of the image.
		if math.Abs(a.y-b.y) > 1e-4 {
			if a.y > b.y {
				return -1
			}
			return 1
		}
		if a.x < b.x {
			return -1
		}
		if a.x > b.x {
			return 1
		}
		return 0
	})
}

func recognizeCGImage(cgImg uintptr, langs []string) (outText string, outErr error) {
	useLangs := normalizeVisionLangs(langs)

	pool(func() {
		reqCls := objc.GetClass("VNRecognizeTextRequest")
		handlerCls := objc.GetClass("VNImageRequestHandler")
		if reqCls == 0 || handlerCls == 0 {
			outErr = errors.New("macos: Vision classes unavailable")
			return
		}

		req := objc.ID(reqCls).Send(sel("alloc")).Send(sel("init"))
		if req == 0 {
			outErr = errors.New("macos: failed to allocate VNRecognizeTextRequest")
			return
		}
		defer req.Send(sel("release"))

		// VNRequestTextRecognitionLevelAccurate = 0
		req.Send(sel("setRecognitionLevel:"), int(0))
		req.Send(sel("setUsesLanguageCorrection:"), true)

		langArr := objc.ID(objc.GetClass("NSMutableArray")).Send(sel("arrayWithCapacity:"), uint(len(useLangs)))
		for _, l := range useLangs {
			langArr.Send(sel("addObject:"), nsString(l))
		}
		req.Send(sel("setRecognitionLanguages:"), langArr)

		emptyOpts := objc.ID(objc.GetClass("NSDictionary")).Send(sel("dictionary"))
		handler := objc.ID(handlerCls).Send(sel("alloc")).Send(sel("initWithCGImage:options:"), cgImg, emptyOpts)
		if handler == 0 {
			outErr = errors.New("macos: failed to initialize VNImageRequestHandler")
			return
		}
		defer handler.Send(sel("release"))

		reqArr := objc.ID(objc.GetClass("NSArray")).Send(sel("arrayWithObject:"), req)
		var nsErr objc.ID
		ok := objc.Send[bool](handler, sel("performRequests:error:"), reqArr, unsafe.Pointer(&nsErr))
		if !ok {
			msg := "performRequests returned false"
			if nsErr != 0 {
				if desc := strings.TrimSpace(goString(nsErr.Send(sel("localizedDescription")))); desc != "" {
					msg = desc
				}
			}
			outErr = fmt.Errorf("macos: Vision OCR failed: %s", msg)
			return
		}

		results := req.Send(sel("results"))
		if results == 0 {
			return
		}
		count := objc.Send[uint](results, sel("count"))
		if count == 0 {
			return
		}

		lines := make([]visionLine, 0, count)
		for i := range count {
			obs := results.Send(sel("objectAtIndex:"), i)
			if obs == 0 {
				continue
			}
			cands := obs.Send(sel("topCandidates:"), uint(1))
			if cands == 0 || objc.Send[uint](cands, sel("count")) == 0 {
				continue
			}
			top := cands.Send(sel("objectAtIndex:"), uint(0))
			if top == 0 {
				continue
			}
			s := strings.TrimSpace(goString(top.Send(sel("string"))))
			if s == "" {
				continue
			}
			bbox := objc.Send[cgRect](obs, sel("boundingBox"))
			lines = append(lines, visionLine{
				text: s,
				x:    bbox.X,
				y:    bbox.Y,
			})
		}

		sortVisionLinesTopToBottom(lines)
		parts := make([]string, 0, len(lines))
		for _, l := range lines {
			parts = append(parts, l.text)
		}
		outText = strings.Join(parts, "\n")
	})

	return outText, outErr
}
