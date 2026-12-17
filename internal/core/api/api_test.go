package api

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeProvider struct{ st Status }

func (f fakeProvider) Status() Status { return f.st }

type panicProvider struct{}

func (panicProvider) Status() Status { panic("boom") }

func TestOptions_Validation(t *testing.T) {
	p, c := fakeProvider{}, &fakeCanceler{}
	var nilProvider StatusProvider
	var nilCanceler Canceler
	tests := []struct {
		name string
		p    StatusProvider
		c    Canceler
		opt  Options
	}{
		{"nil provider", nilProvider, c, Options{}},
		{"nil canceler", p, nilCanceler, Options{}},
		{"negative cancel timeout", p, c, Options{CancelTimeout: -1}},
		{"negative header timeout", p, c, Options{ReadHeaderTimeout: -1}},
		{"negative shutdown timeout", p, c, Options{ShutdownTimeout: -1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := New(tt.p, tt.c, tt.opt); !errors.Is(err, ErrBadOptions) {
				t.Fatalf("err = %v, want ErrBadOptions", err)
			}
		})
	}
}

func TestOptions_Defaults(t *testing.T) {
	s, err := New(fakeProvider{}, &fakeCanceler{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	o := s.opt
	if o.SocketPath != DefaultSocketPath || o.SocketMode != 0o660 ||
		o.CancelTimeout != 2*time.Second || o.ReadHeaderTimeout != 5*time.Second ||
		o.ShutdownTimeout != 2*time.Second || o.Now == nil {
		t.Fatalf("defaults not applied: %+v", o)
	}
}

func TestStore_ZeroValueIsOK(t *testing.T) {
	var s Store
	st := s.Status()
	if st.Level != 0 || st.LevelName != "ok" || st.Countdown != nil {
		t.Fatalf("zero store = %+v", st)
	}
}

func TestStore_SetThenStatus(t *testing.T) {
	var s Store
	s.Set(Status{Level: 3, LevelName: "x"})
	if got := s.Status(); got.Level != 3 || got.LevelName != "x" {
		t.Fatalf("got %+v", got)
	}
}

func TestStore_ConcurrentSetAndRead(*testing.T) {
	var s Store
	var stop atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; !stop.Load(); i++ {
			s.Set(Status{Level: i % 6, LevelName: "l"})
		}
	}()
	for range 1000 {
		_ = s.Status()
	}
	stop.Store(true)
	wg.Wait()
}
