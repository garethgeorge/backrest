package logging

import (
	"context"
	"io"

	"github.com/garethgeorge/backrest/internal/ioutil"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

type contextKey int

const (
	contextKeyLogWriter contextKey = iota
	contextKeyLogger
)

func WriterFromContext(ctx context.Context) io.Writer {
	if ctx == nil {
		return nil
	}
	writer, ok := ctx.Value(contextKeyLogWriter).(io.Writer)
	if !ok {
		return nil
	}
	return writer
}

func ContextWithWriter(ctx context.Context, logger io.Writer) context.Context {
	return context.WithValue(ctx, contextKeyLogWriter, logger)
}

func ContextWithLogger(ctx context.Context, logger *zap.Logger) context.Context {
	return context.WithValue(ctx, contextKeyLogger, logger)
}

// LoggerFromContext returns the task/hook logger attached to ctx, or nil if none is set.
func LoggerFromContext(ctx context.Context) *zap.Logger {
	if ctx == nil {
		return nil
	}
	logger, ok := ctx.Value(contextKeyLogger).(*zap.Logger)
	if !ok {
		return nil
	}
	return logger
}

// FromContext returns the logger attached to ctx, falling back to zap.L().
func FromContext(ctx context.Context) *zap.Logger {
	if l := LoggerFromContext(ctx); l != nil {
		return l
	}
	return zap.L()
}

// Logger returns a logger from the context, or the global logger if none is found.
// this is somewhat expensive, it should be called once per task.
func Logger(ctx context.Context, prefix string) *zap.Logger {
	writer := WriterFromContext(ctx)
	if writer == nil {
		return zap.L()
	}

	// Create a console logger from the default global logger at at least warn level
	warnCore, err := zapcore.NewIncreaseLevelCore(zap.L().Core(), zapcore.WarnLevel)
	if err != nil {
		warnCore = zap.L().Core()
	}

	// Additionally, write logs to the writer at debug level.
	p := zap.NewProductionEncoderConfig()
	p.EncodeTime = zapcore.TimeEncoderOfLayout("15:04:05.000Z07:00")
	fe := zapcore.NewConsoleEncoder(p)
	l := zap.New(zapcore.NewTee(
		warnCore,
		zapcore.NewCore(fe, zapcore.Lock(zapcore.AddSync(&ioutil.LinePrefixer{W: writer, Prefix: []byte(prefix)})), zapcore.DebugLevel),
	))
	return l
}
