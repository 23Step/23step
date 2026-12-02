package contract

import "fmt"

// DedupeTrigger reports whether a frame of this trigger may be marked
// identical to the previous frame. Clicks and keys are always kept so the
// action itself is visible even when the pixels have not changed yet.
func DedupeTrigger(trigger string) bool {
	switch trigger {
	case TriggerClick, TriggerKey:
		return false
	default:
		return true
	}
}

// FrameDedupe compares each frame only with the immediately previous frame,
// and only when every pixel matches. identical_to_seq points at the frame
// that owns the stored PNG (the last frame that was not a duplicate).
type FrameDedupe struct {
	prev    ImageFingerprint
	prevSeq int
	canon   int
}

// Reset forgets the previous frame. Call it when a new run starts.
func (d *FrameDedupe) Reset() {
	if d == nil {
		return
	}
	*d = FrameDedupe{}
}

// Consider classifies rawPNG. identicalTo is non-zero when the frame is an
// exact pixel match of the immediately previous frame and the trigger allows
// dedupe. thumb is nil for a duplicate.
func (d *FrameDedupe) Consider(trigger string, rawPNG []byte, seq int) (fp ImageFingerprint, identicalTo int, thumb []byte, err error) {
	if d == nil {
		return ImageFingerprint{}, 0, nil, fmt.Errorf("nil dedupe")
	}
	allow := DedupeTrigger(trigger) && d.prevSeq > 0 && d.prev.PixelSHA != ""
	var dup bool
	fp, dup, thumb, err = AnalyzeFramePNG(rawPNG, d.prev, allow)
	if err != nil {
		d.prev = ImageFingerprint{}
		d.prevSeq = 0
		return ImageFingerprint{}, 0, nil, err
	}
	if dup && d.canon > 0 && d.canon < seq {
		identicalTo = d.canon
	} else {
		d.canon = seq
		identicalTo = 0
	}
	d.prev = fp
	d.prevSeq = seq
	return fp, identicalTo, thumb, nil
}
