package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/anthropicproxy"
)

func anthropicProxy(ctx context.Context, args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("anthropic-proxy", flag.ContinueOnError)
	fs.SetOutput(errOut)
	port := fs.Int("port", 8765, "loopback port (0 selects an available port)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 || *port < 0 || *port > 65535 {
		_, _ = fmt.Fprintln(errOut, "invalid proxy port or arguments")
		return 2
	}
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(*port)))
	if err != nil {
		_, _ = fmt.Fprintln(errOut, "cannot start loopback proxy:", err)
		return 2
	}
	server := &http.Server{Handler: anthropicproxy.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 5 * time.Minute, WriteTimeout: 56 * time.Minute, BaseContext: func(net.Listener) context.Context { return ctx }}
	_, _ = fmt.Fprintf(out, "http://%s/v1\n", listener.Addr())
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = server.Close()
		case <-done:
		}
	}()
	err = server.Serve(listener)
	close(done)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		_, _ = fmt.Fprintln(errOut, "proxy stopped:", err)
		return 5
	}
	return 0
}
