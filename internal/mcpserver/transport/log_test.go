package transport

import (
	"io"
	"log/slog"
)

func slogTo(w io.Writer) { slog.SetDefault(slog.New(slog.NewJSONHandler(w, nil))) }
