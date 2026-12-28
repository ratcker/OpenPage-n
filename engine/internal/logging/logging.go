// Package logging задаёт общий формат журналов для команд движка.
package logging

import (
	"io"
	"log/slog"
	"os"
)

func Setup(component string, out io.Writer) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(os.Getenv("ENGINE_LOG_LEVEL"))); err != nil {
		level = slog.LevelInfo
	}
	logger := slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger.With("component", component))
}
