package me

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/labstack/echo/v5"
	"whereiseveryone/internal/telemetry"
	"whereiseveryone/internal/webapi"
	"whereiseveryone/internal/webapi/jsonerr"
	"whereiseveryone/pkg/id"
)

// SetTelemetryStore configures durable production diagnostics.
func (m *mux) SetTelemetryStore(store telemetry.Store) {
	m.telemetry = store
}

// recordTelemetry
//
// @summary upload bounded mobile battery, location, and failure diagnostics
// @description Up to 10 events/16 KiB; 5 batches/min/account/process; UUID retries deduplicate.
// @tags me
// @security Bearer
// @accept json
// @param request body telemetryRequest true "diagnostic event batch"
// @success 204 "durably saved"
// @failure 400,401,403,413,415,429,500,503 {object} jsonerr.JSONError
// @header 429 {string} Retry-After "Minimum delay in seconds before retrying"
// @router /me/telemetry [POST]
//
//nolint:wrapcheck // Echo owns HTTP response-write errors.
func (m *mux) recordTelemetry(c *echo.Context) error {
	token, err := webapi.GetJWTToken(c)
	if err != nil {
		return jsonerr.EchoForbiddenError().Echo(c)
	}
	userID, err := id.FromString(token.ID)
	if err != nil || userID == id.ZeroID {
		return jsonerr.EchoForbiddenError().Echo(c)
	}
	if retry := m.telemetryLimit.allow(m.timer.Now(), userID); retry > 0 {
		seconds := (retry + time.Second - 1) / time.Second
		c.Response().Header().Set("Retry-After", strconv.FormatInt(int64(seconds), 10))
		return jsonerr.EchoError(http.StatusTooManyRequests, "too many requests", nil).Echo(c)
	}
	var request telemetryRequest
	decoder := json.NewDecoder(c.Request().Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return jsonerr.EchoInvalidRequestError(errors.New("invalid telemetry batch")).Echo(c)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return jsonerr.EchoInvalidRequestError(errors.New("telemetry body must contain one object")).Echo(c)
	}
	if len(request.Events) == 0 || len(request.Events) > telemetry.MaxBatchSize {
		return jsonerr.EchoInvalidRequestError(errors.New("telemetry batch must contain 1 to 10 events")).Echo(c)
	}
	for i, event := range request.Events {
		if err := event.Validate(); err != nil {
			return jsonerr.EchoInvalidRequestError(err).Echo(c)
		}
		request.Events[i] = event.Normalize()
	}
	if m.telemetry == nil {
		return jsonerr.EchoError(http.StatusServiceUnavailable, "telemetry unavailable", nil).Echo(c)
	}
	ctx, cancel := webapi.DatabaseRequestContext(c.Request().Context())
	defer cancel()
	if err := m.telemetry.Save(ctx, userID, request.Events, m.timer.Now()); err != nil {
		return jsonerr.EchoInternalError(err).Echo(c)
	}
	return c.NoContent(http.StatusNoContent)
}

type telemetryRequest struct {
	Events []telemetry.Event `json:"events" validate:"required,min=1,max=10"`
}
