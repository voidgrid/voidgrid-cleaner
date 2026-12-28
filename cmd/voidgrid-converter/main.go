// Command voidgrid-converter converts titles on disc images for voidgrid-cleaner.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/voidgrid/voidgrid-cleaner/internal/converter"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	s := &converter.Server{
		Token: os.Getenv("VGC_CONVERTER_TOKEN"),
		Tag:   os.Getenv("VGC_CONVERTER_TAG"),
		Out:   os.Getenv("VGC_CONVERTER_OUTPUT"),
		Run:   converter.Run,
	}
	for _, r := range strings.Split(os.Getenv("VGC_CONVERTER_INPUT"), ",") {
		if r = strings.TrimSpace(r); r != "" {
			if !filepath.IsAbs(r) {
				return errors.New("VGC_CONVERTER_INPUT must be full paths")
			}
			s.Roots = append(s.Roots, r)
		}
	}
	if s.Token == "" || s.Tag == "" || len(s.Roots) == 0 || !filepath.IsAbs(s.Out) {
		return errors.New("VGC_CONVERTER_TOKEN, VGC_CONVERTER_TAG, VGC_CONVERTER_INPUT and VGC_CONVERTER_OUTPUT are required")
	}
	addr := os.Getenv("VGC_CONVERTER_LISTEN")
	if addr == "" {
		addr = ":8791"
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	s.Start(ctx)
	srv := &http.Server{Addr: addr, Handler: s.Handler(ctx), ReadHeaderTimeout: 10 * time.Second, WriteTimeout: 5 * time.Minute}
	go func() {
		<-ctx.Done()
		stop, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		_ = srv.Shutdown(stop)
	}()
	log.Printf("converter: listening on %q", addr) //nolint:gosec // G706: the operator's own setting, quoted
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
