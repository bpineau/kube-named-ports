package cmd

import (
	"errors"
	"fmt"
	"io"
	"log/syslog"
	"os"
	"strings"

	"github.com/go-logr/logr"
	"github.com/go-logr/zerologr"
	"github.com/rs/zerolog"
)

type logOptions struct{ Level, Output, Server string }

// Syslog has no trace level, so trace messages use DEBUG priority.
type syslogOutput struct{ zerolog.LevelWriter }

func (w syslogOutput) WriteLevel(level zerolog.Level, p []byte) (int, error) {
	return w.LevelWriter.WriteLevel(max(level, zerolog.DebugLevel), p)
}

func (o logOptions) logger() (logr.Logger, io.Closer, error) {
	name := strings.ToLower(o.Level)
	if name == "warning" {
		name = "warn"
	}
	level, err := zerolog.ParseLevel(name)
	if err != nil || level < zerolog.TraceLevel || level > zerolog.PanicLevel || level.String() != name {
		return logr.Logger{}, nil, fmt.Errorf("unknown log level %q", o.Level)
	}

	var output io.Writer
	var closer io.Closer
	switch o.Output {
	case "stdout":
		output = os.Stdout
	case "stderr":
		output = os.Stderr
	case "syslog":
		if o.Server == "" {
			return logr.Logger{}, nil, errors.New("specify log-server when using syslog")
		}
		w, err := syslog.Dial("udp", o.Server, syslog.LOG_USER, appName)
		if err != nil {
			return logr.Logger{}, nil, fmt.Errorf("connect to syslog: %w", err)
		}
		output, closer = syslogOutput{zerolog.SyslogLevelWriter(w)}, w
	default:
		return logr.Logger{}, nil, fmt.Errorf("unknown log output %q", o.Output)
	}
	zerologr.SetMaxV(2) // V(2) maps to trace. The logger applies the configured threshold.
	logger := zerolog.New(output).Level(level).With().Timestamp().Logger()
	return logr.New(zerologr.NewLogSink(&logger)), closer, nil
}
