// Package logger configures structured UTC application logs.
package logger

import (
	"fmt"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/sirupsen/logrus"
)

// Logger is the structured logging interface used by application components.
type Logger logrus.FieldLogger

// NewLogger writes one JSON record per line, including a UTC timestamp.
func NewLogger() *logrus.Logger {
	l := logrus.New()
	l.SetFormatter(&utcJSONFormatter{})
	return l
}

type utcJSONFormatter struct{}

func (*utcJSONFormatter) Format(entry *logrus.Entry) ([]byte, error) {
	copyEntry := *entry
	copyEntry.Time = entry.Time.UTC()
	formatter := logrus.JSONFormatter{TimestampFormat: time.RFC3339Nano}
	encoded, err := formatter.Format(&copyEntry)
	if err != nil {
		return nil, fmt.Errorf("format JSON log: %w", err)
	}
	return encoded, nil
}

// MakeEchoLogEntry adds request metadata to a structured log entry.
func MakeEchoLogEntry(logger Logger, c *echo.Context) *logrus.Entry {
	if c == nil {
		return logger.WithFields(logrus.Fields{
			"component": "server",
		})
	}

	return logger.WithFields(logrus.Fields{
		"component":      "http",
		"method":         c.Request().Method,
		"path":           c.Path(),
		"uri":            c.Request().RequestURI,
		"ip":             c.RealIP(),
		"correlation_id": c.Response().Header().Get(echo.HeaderXRequestID),
	})
}
