package main

import (
	"image"
	"image/draw"
	"math"
	"time"
)

type FeedConfig struct {
	Name          string `json:"name"`
	Scene         string `json:"scene"`
	RawSource     string `json:"rawSource"`
	DelayedSource string `json:"delayedSource"`
	BlockedCard   string `json:"blockedCard"`
}

// Feed holds the block/unblock decision for one overlay. Pure logic, no OBS calls.
type Feed struct {
	Cfg         FeedConfig
	detect      func(*image.NRGBA) (map[string]float32, error)
	labels      map[string]bool
	threshold   float32
	delay       time.Duration
	blocked     bool
	muted       bool // we muted the delayed copy, so unblocking must unmute it
	allowed     bool // streamer pressed Restore: let this clip play until it ends
	lastContent time.Time
	seen        string // the last checked screenshot: a hash, or "" when it must be checked again
	seenEmpty   bool
	signal      *donations // nil when the platform has none
	suspect     bool       // the last screenshot was over the threshold, but below sure
}

// sure blocks on one screenshot. A lower score over the threshold needs two in a row: single odd
// video frames of cats scored up to 0.66, real NSFW donations 0.95 and more.
const sure = 0.85

func (f *Feed) idle() bool { return f.seen != "" && f.seenEmpty && !f.blocked }

// asleep: nothing is showing, and the platform will tell when that changes.
func (f *Feed) asleep(now time.Time) bool { return f.idle() && f.signal.quiet(now) }

type Action int

const (
	None Action = iota
	Block
	Unblock
)

// StepUnchanged answers for the same screenshot as last time, without decoding or scoring it
// again. ok is false when it is new.
func (f *Feed) StepUnchanged(now time.Time, hash string) (action Action, ok bool) {
	if f.seen == "" || f.seen != hash {
		return None, false
	}
	if f.seenEmpty {
		return f.stepEmpty(now), true
	}
	f.lastContent = now
	return None, true
}

func (f *Feed) stepEmpty(now time.Time) Action {
	f.allowed, f.suspect = false, false
	// Unblock only once the last flagged frame has left the delay buffer.
	if f.blocked && now.Sub(f.lastContent) >= f.delay+500*time.Millisecond {
		f.blocked = false
		return Unblock
	}
	return None
}

// Step returns the action to take and, for Block, the labels that triggered it.
func (f *Feed) Step(now time.Time, hash string, img *image.NRGBA) (Action, map[string]float32, error) {
	f.seen = "" // stays unset when scoring fails, so the picture is tried again
	if isEmpty(img) {
		f.seen, f.seenEmpty = hash, true
		return f.stepEmpty(now), nil, nil
	}
	f.lastContent = now
	if f.blocked || f.allowed {
		return None, nil, nil // not scored, so not seen
	}
	over := false
	for _, r := range regions(img) {
		scores, err := f.detect(r)
		if err != nil {
			return None, nil, err
		}
		// Classes are exclusive probabilities, so add them: porn 0.3 + hentai 0.3 is 0.6 NSFW.
		hits, total := map[string]float32{}, float32(0)
		for l, s := range scores {
			if f.labels[l] {
				hits[l], total = s, total+s
			}
		}
		if total >= sure || total >= f.threshold && f.suspect {
			f.blocked, f.suspect = true, false
			return Block, hits, nil
		}
		over = over || total >= f.threshold
	}
	f.suspect = over
	if over {
		return None, nil, nil // not seen, so a still picture gets its second score too
	}
	f.seen, f.seenEmpty = hash, false
	return None, nil, nil
}

// isEmpty: between clips the overlay is fully transparent (or one flat colour).
func isEmpty(img *image.NRGBA) bool {
	var isum, isq uint64
	transparent := true
	for i := 0; i < len(img.Pix); i += 4 {
		if img.Pix[i+3] != 0 {
			transparent = false
		}
		for _, v := range img.Pix[i : i+3] {
			isum, isq = isum+uint64(v), isq+uint64(v)*uint64(v)
		}
	}
	n, sum, sq := float64(len(img.Pix)/4*3), float64(isum), float64(isq)
	mean := sum / n
	return transparent || math.Sqrt(sq/n-mean*mean) < 2
}

// Restore unblocks by hand (false positive); detection resumes with the next clip.
func (f *Feed) Restore() {
	f.blocked, f.allowed = false, true
}

func toNRGBA(img image.Image) *image.NRGBA {
	if n, ok := img.(*image.NRGBA); ok {
		return n
	}
	n := image.NewNRGBA(img.Bounds())
	draw.Draw(n, n.Bounds(), img, img.Bounds().Min, draw.Src)
	return n
}
