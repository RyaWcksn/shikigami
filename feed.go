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
}

type Action int

const (
	None Action = iota
	Block
	Unblock
)

// Step returns the action to take and, for Block, the labels that triggered it.
func (f *Feed) Step(now time.Time, img *image.NRGBA) (Action, map[string]float32, error) {
	if isEmpty(img) {
		f.allowed = false
		// Unblock only once the last flagged frame has left the delay buffer.
		if f.blocked && now.Sub(f.lastContent) >= f.delay+500*time.Millisecond {
			f.blocked = false
			return Unblock, nil, nil
		}
		return None, nil, nil
	}
	f.lastContent = now
	if f.blocked || f.allowed {
		return None, nil, nil
	}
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
		if total >= f.threshold {
			f.blocked = true
			return Block, hits, nil
		}
	}
	return None, nil, nil
}

// isEmpty: between clips the overlay is fully transparent (or one flat colour).
func isEmpty(img *image.NRGBA) bool {
	var n, sum, sq float64
	transparent := true
	for i := 0; i < len(img.Pix); i += 4 {
		if img.Pix[i+3] != 0 {
			transparent = false
		}
		for _, v := range img.Pix[i : i+3] {
			n, sum, sq = n+1, sum+float64(v), sq+float64(v)*float64(v)
		}
	}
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
