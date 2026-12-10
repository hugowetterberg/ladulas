//go:build linux

package scanner

import "testing"

func TestScanUsesIdleIOClass(t *testing.T) {
	s := New(nil, nil)

	var class int

	err := s.onScanThread(func() error {
		var err error

		class, err = ioClass()

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	if class != ioprioClassIdle {
		t.Errorf("scan thread I/O class %d, want idle (%d)", class, ioprioClassIdle)
	}

	s = New(nil, nil, WithIdleIO(false))

	err = s.onScanThread(func() error {
		var err error

		class, err = ioClass()

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	if class == ioprioClassIdle {
		t.Error("idle I/O class used although disabled")
	}
}
