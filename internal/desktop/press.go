package desktop

// PressTwice is §12's confirmation for what cannot be undone: removing a key,
// handing one to a paired machine, ending a pairing, taking back a promise.
//
// The first press turns the button into the sentence it would carry out —
// naming the thing it would do it to — and calls nothing; only the second
// acts. Leaving disarms it: a sheet closed, a different machine picked, a
// call that failed. It asks twice rather than opening a dialog because a
// dialog's Yes is the same place on the screen every time, and the second
// press is meant to be what a stray click cannot produce.
//
// It is the viewer's `asked` flag, as a value, so that the rule is written
// once and tested here rather than re-spelled beside every button. Use it on
// one goroutine — the UI's.
type PressTwice struct {
	// Idle is the button before the first press, and Armed after it.
	Idle  string
	Armed string
	// Note is said beside the button once it is armed: what the second
	// press does, and why it cannot be taken back.
	Note string

	armed bool
}

// Press is a press of the button, and says whether this one acts. The first
// press of an idle button arms it and does not; the press after that does,
// and leaves the button idle again, so that a call which fails has to be
// asked for twice once more.
func (p *PressTwice) Press() bool {
	if !p.armed {
		p.armed = true

		return false
	}

	p.armed = false

	return true
}

// Disarm puts the button back to idle without acting. It is what leaving
// does.
func (p *PressTwice) Disarm() {
	p.armed = false
}

// IsArmed says the next press acts.
func (p *PressTwice) IsArmed() bool {
	return p.armed
}

// Label is what the button says now.
func (p *PressTwice) Label() string {
	if p.armed {
		return p.Armed
	}

	return p.Idle
}

// Said is the note beside the button now, empty while it is idle.
func (p *PressTwice) Said() string {
	if p.armed {
		return p.Note
	}

	return ""
}
