package main

import (
	_ "embed"
	"hash/maphash"
	"image"
	"slices"
	"unsafe"

	ort "github.com/yalue/onnxruntime_go"
)

// GantMan/nsfw_model MobileNetV2 (MIT, see third_party/), converted from its TFLite release with tf2onnx.
// Input [1,224,224,3] NHWC RGB 0..1, output [1,5] softmax probabilities in this order:
const size = 224

var labels = []string{"drawings", "hentai", "neutral", "porn", "sexy"}

//go:embed nsfw_mobilenet_v2.onnx
var model []byte

type Detector struct {
	sess *ort.AdvancedSession
	in   *ort.Tensor[float32]
	out  *ort.Tensor[float32]
	seed maphash.Seed
	last map[uint64]map[string]float32 // scores by picture
}

func NewDetector(libPath string) (*Detector, error) {
	ort.SetSharedLibraryPath(libPath)
	if err := ort.InitializeEnvironment(); err != nil {
		return nil, err
	}
	if err := ort.DisableTelemetry(); err != nil { // on by default in Microsoft's Windows build
		return nil, err
	}
	in, err := ort.NewEmptyTensor[float32](ort.NewShape(1, size, size, 3))
	if err != nil {
		return nil, err
	}
	out, err := ort.NewEmptyTensor[float32](ort.NewShape(1, int64(len(labels))))
	if err != nil {
		return nil, err
	}
	// One thread, no spin-waiting: default ORT spins all cores between runs and
	// steals CPU from OBS/the game for no speed gain at our ~4 frames/s.
	opts, err := ort.NewSessionOptions()
	if err != nil {
		return nil, err
	}
	defer opts.Destroy()
	for _, e := range []error{opts.SetIntraOpNumThreads(1), opts.SetInterOpNumThreads(1),
		opts.AddSessionConfigEntry("session.intra_op.allow_spinning", "0"),
		// Without its memory pool, and with trimMemory below, the detector needs 38 MB instead of 62, at the same speed.
		opts.SetCpuMemArena(false)} {
		if e != nil {
			return nil, e
		}
	}
	sess, err := ort.NewAdvancedSessionWithONNXData(model, []string{"input"}, []string{"Identity"},
		[]ort.Value{in}, []ort.Value{out}, opts)
	if err != nil {
		return nil, err
	}
	trimMemory()
	return &Detector{sess, in, out, maphash.MakeSeed(), map[uint64]map[string]float32{}}, nil
}

// Detect returns the probability of each class; they sum to 1. The same picture isn't scored twice:
// next to a playing video, the donor's text and avatar stay the same.
func (d *Detector) Detect(img *image.NRGBA) (map[string]float32, error) {
	in := d.in.GetData()
	preprocess(img, in)
	key := maphash.Bytes(d.seed, unsafe.Slice((*byte)(unsafe.Pointer(&in[0])), len(in)*4))
	if scores, ok := d.last[key]; ok {
		return scores, nil
	}
	if err := d.sess.Run(); err != nil {
		return nil, err
	}
	scores := map[string]float32{}
	for i, l := range labels {
		scores[l] = d.out.GetData()[i]
	}
	if len(d.last) >= 8*maxRegions {
		clear(d.last)
	}
	d.last[key] = scores
	return scores, nil
}

// preprocess mirrors the model's Keras loader: stretch to 224x224 with PIL NEAREST,
// drop alpha, scale to 0..1, NHWC RGB.
func preprocess(img *image.NRGBA, dst []float32) {
	b := img.Bounds()
	xs, ys := nearest(b.Dx()), nearest(b.Dy())
	for oy, y := range ys {
		for ox, x := range xs {
			p := img.NRGBAAt(b.Min.X+x, b.Min.Y+y)
			i := (oy*size + ox) * 3
			dst[i], dst[i+1], dst[i+2] = float32(p.R)/255, float32(p.G)/255, float32(p.B)/255
		}
	}
}

// nearest maps output to input pixels like PIL's ImagingScaleAffine: it adds the scale step
// by step, which rounds differently from (o+0.5)*scale when that lands on a whole number.
func nearest(n int) (idx [size]int) {
	s := float64(n) / size
	for o, v := 0, s*0.5; o < size; o, v = o+1, v+s {
		idx[o] = min(int(v), n-1)
	}
	return idx
}

const (
	maxRegions = 6  // model runs per frame, at most
	minRegion  = 40 // px; smaller blocks are text and icons
)

// regions returns the frame followed by the blocks inside it. A photo on a donation card is a small
// part of the overlay, and the model misses it unless it sees the photo on its own.
// Blocks nearly as big as the one they came from are split further but not scored: the same picture
// cropped by 2 px is only another chance for a false alarm.
// shortcut: only splits on flat backgrounds, use an object detector if patterned card themes hide photos.
func regions(img *image.NRGBA) []*image.NRGBA {
	queue := []image.Rectangle{img.Bounds()}
	scored := []image.Rectangle{img.Bounds()} // for each in queue, the scored block it is in
	out := []*image.NRGBA{img}
	area := func(r image.Rectangle) int { return r.Dx() * r.Dy() }
	for i := 0; i < len(queue) && len(queue) < maxRegions; i++ {
		blocks := split(img, queue[i])
		slices.SortFunc(blocks, func(a, b image.Rectangle) int { return area(b) - area(a) })
		for _, b := range blocks {
			if b != queue[i] && b.Dx() >= minRegion && b.Dy() >= minRegion && len(queue) < maxRegions {
				from := scored[i]
				if area(b)*10 < area(from)*9 {
					from = b
					out = append(out, img.SubImage(b).(*image.NRGBA))
				}
				queue, scored = append(queue, b), append(scored, from)
			}
		}
	}
	return out
}

// split cuts r along the rows, then the columns, that hold only its most common colour.
func split(img *image.NRGBA, r image.Rectangle) (blocks []image.Rectangle) {
	bg := background(img, r)
	for _, y := range runs(r.Min.Y, r.Max.Y, func(y int) bool { return flat(img, image.Rect(r.Min.X, y, r.Max.X, y+1), bg) }) {
		for _, x := range runs(r.Min.X, r.Max.X, func(x int) bool { return flat(img, image.Rect(x, y[0], x+1, y[1]), bg) }) {
			blocks = append(blocks, image.Rect(x[0], y[0], x[1], y[1]))
		}
	}
	return blocks
}

// runs returns the [start, end) stretches between empty lines.
func runs(from, to int, empty func(int) bool) (out [][2]int) {
	start := -1
	for i := from; i <= to; i++ {
		if i < to && !empty(i) {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			out, start = append(out, [2]int{start, i}), -1
		}
	}
	return out
}

// flat allows 3% other pixels, so a card's thin border or shadow doesn't join everything together.
func flat(img *image.NRGBA, r image.Rectangle, bg [4]uint8) bool {
	left := 3 * r.Dx() * r.Dy() / 100
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			p := pixel(img, x, y)
			for c := range p {
				if max(p[c], bg[c])-min(p[c], bg[c]) > 16 {
					if left == 0 {
						return false
					}
					left--
					break
				}
			}
		}
	}
	return true
}

func background(img *image.NRGBA, r image.Rectangle) (bg [4]uint8) {
	count, best := make([]int32, 1<<16), int32(0) // by the top 4 bits of each channel
	for y := r.Min.Y; y < r.Max.Y; y += 2 {
		for x := r.Min.X; x < r.Max.X; x += 2 {
			p := pixel(img, x, y)
			k := int(p[0]>>4)<<12 | int(p[1]>>4)<<8 | int(p[2]>>4)<<4 | int(p[3]>>4)
			count[k]++
			if count[k] > best {
				best, bg = count[k], p
			}
		}
	}
	return bg
}

// pixel treats nearly transparent pixels as all the same colour.
func pixel(img *image.NRGBA, x, y int) [4]uint8 {
	p := [4]uint8(img.Pix[img.PixOffset(x, y):])
	if p[3] < 32 {
		return [4]uint8{}
	}
	return p
}
