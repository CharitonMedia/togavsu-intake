package main

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

type servingModule struct {
	started, seeded bool
	watchErr        error
}

func (m *servingModule) Seed(context.Context) error         { m.seeded = true; return nil }
func (m *servingModule) StartWatches(context.Context) error { m.started = true; return m.watchErr }
func (*servingModule) Handler() http.Handler                { return http.NewServeMux() }
func TestServeStartsPaymentWatches(t *testing.T) {
	m := &servingModule{}
	listenErr := errors.New("synthetic listener stopped")
	err := serveModule(context.Background(), m, func(h http.Handler) error {
		if !m.started || !m.seeded || h == nil {
			t.Fatal("serve listened without starting watches")
		}
		return listenErr
	})
	if !errors.Is(err, listenErr) {
		t.Fatal(err)
	}
	m = &servingModule{watchErr: errors.New("synthetic watch settings failure")}
	err = serveModule(context.Background(), m, func(http.Handler) error { t.Fatal("serve ignored watch startup failure"); return nil })
	if !errors.Is(err, m.watchErr) {
		t.Fatal(err)
	}
}
