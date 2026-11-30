package webapi_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/labstack/echo/v5"
	"github.com/sirupsen/logrus"
	"whereiseveryone/internal/telemetry"
	"whereiseveryone/internal/webapi"
	"whereiseveryone/internal/webapi/auth"
	"whereiseveryone/internal/webapi/me"
	"whereiseveryone/pkg/id"
	"whereiseveryone/pkg/jwt"
)

const validTelemetryEvent = `{"event_id":"12345678-ABCD-1234-1234-123456789ABC","occurred_at":1,"type":"error","app_version":"0.9","tracking_mode":"background","component":"LocationService","message":"Location upload failed","error_type":"java.io.IOException"}`

const validLocationTelemetryEvent = `{
	"event_id":"12345678-ABCD-1234-1234-123456789ABC","occurred_at":1,"type":"location",
	"app_version":"1.0","tracking_mode":"background_walking","component":"LocationService",
	"location":{"duration_ms":60000,"acquisitions":1,"unsuccessful_acquisitions":0,"latency_sample_count":1,
		"average_acquisition_latency_ms":200,"p95_acquisition_latency_ms":200,
		"accuracy_sample_count":1,"average_accuracy_meters":13.5,"p95_accuracy_meters":13.5,
		"fixes_within_20_meters":1,"interval_sample_count":0,"gnss_active_ms":5000,"energy_consumed_nwh":1234}
}`

func TestTelemetryHTTPValidationAndAuthentication(t *testing.T) {
	for _, tc := range []struct {
		name       string
		body       string
		auth       string
		wantStatus int
	}{
		{"valid", `{"events":[` + validTelemetryEvent + `]}`, "valid", 204},
		{"valid location", `{"events":[` + validLocationTelemetryEvent + `]}`, "valid", 204},
		{"location with omitted count", `{"events":[` +
			strings.Replace(validLocationTelemetryEvent, `,"interval_sample_count":0`, "", 1) + `]}`, "valid", 400},
		{"location with unexpected coordinates", `{"events":[` +
			strings.Replace(validLocationTelemetryEvent, `"duration_ms":60000`, `"duration_ms":60000,"lat":1`, 1) + `]}`, "valid", 400},
		{"invalid location rejects mixed batch", `{"events":[` + validTelemetryEvent + "," +
			strings.Replace(validLocationTelemetryEvent, `"unsuccessful_acquisitions":0`, `"unsuccessful_acquisitions":2`, 1) + `]}`, "valid", 400},
		{"missing auth", `{"events":[` + validTelemetryEvent + `]}`, "", 403},
		{"invalid auth", `{"events":[` + validTelemetryEvent + `]}`, "invalid", 403},
		{"empty batch", `{"events":[]}`, "valid", 400},
		{"missing events", `{}`, "valid", 400},
		{"null batch", `{"events":null}`, "valid", 400},
		{"too many events", `{"events":[` + strings.TrimSuffix(strings.Repeat(validTelemetryEvent+",", 11), ",") + `]}`, "valid", 400},
		{"malformed JSON", `{"events":[`, "valid", 400},
		{"trailing object", `{"events":[` + validTelemetryEvent + `]}{}`, "valid", 400},
		{"spoofed owner", `{"user_id":"another-account","events":[` + validTelemetryEvent + `]}`, "valid", 400},
		{"unknown event field", `{"events":[` + strings.TrimSuffix(validTelemetryEvent, "}") + `,"token":"secret"}]}`, "valid", 400},
		{"invalid event", `{"events":[` + strings.Replace(validTelemetryEvent, "background", "invalid", 1) + `]}`, "valid", 400},
		{"partial invalid batch", `{"events":[` + validTelemetryEvent + `,{}]}`, "valid", 400},
		{"incomplete battery", `{"events":[` + strings.Replace(validTelemetryEvent, `"type":"error"`, `"type":"battery","battery":{"duration_ms":1}`, 1) + `]}`, "valid", 400},
		{"oversized body", `{"events":[` + validTelemetryEvent + `]}` + strings.Repeat(" ", webapi.MaxRequestBodyBytes), "valid", 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, store := newTelemetryApp(t)
			response := telemetryRequest(app, tc.body, tc.auth, echo.MIMEApplicationJSON)
			if response.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", response.Code, tc.wantStatus, response.Body.String())
			}
			if tc.wantStatus != 204 {
				if store.calls != 0 {
					t.Fatal("invalid request reached telemetry storage")
				}
				return
			}
			if store.calls != 1 || store.userID != app.store.user.ID || len(store.events) != 1 ||
				store.events[0].EventID != "12345678-abcd-1234-1234-123456789abc" ||
				!store.receivedAt.Equal(app.clock.Now()) {
				t.Fatalf("wrong account, clock, or event persisted: %+v", store)
			}
			if tc.name == "valid location" {
				event := store.events[0]
				if event.Type != "location" || event.TrackingMode != telemetry.ModeBackgroundWalking ||
					event.Location == nil || event.Location.AverageAccuracyMeters == nil || *event.Location.AverageAccuracyMeters != 13.5 {
					t.Fatalf("location payload was not passed to storage: %+v", event)
				}
			}
			if store.ctx == nil || !errors.Is(store.ctx.Err(), context.Canceled) {
				t.Fatal("handler failed to release its database context")
			}
			if _, ok := store.ctx.Deadline(); !ok {
				t.Fatal("telemetry persistence has no deadline")
			}
		})
	}
}

func TestTelemetryHTTPContentTypeAndStoreFailure(t *testing.T) {
	app, store := newTelemetryApp(t)
	body := `{"events":[` + validTelemetryEvent + `]}`
	response := telemetryRequest(app, body, "valid", "text/plain")
	if response.Code != http.StatusUnsupportedMediaType || store.calls != 0 {
		t.Fatalf("non-JSON request status = %d, store calls = %d", response.Code, store.calls)
	}
	store.err = errors.New("private database details")
	response = telemetryRequest(app, body, "valid", echo.MIMEApplicationJSON)
	if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "private database details") {
		t.Fatalf("database failure leaked or acknowledged: %d %s", response.Code, response.Body.String())
	}
}

func TestTelemetryHTTPRevokedSession(t *testing.T) {
	app, store := newTelemetryApp(t)
	app.store.user.Auth.DeviceToken = ""
	response := telemetryRequest(app, `{"events":[`+validTelemetryEvent+`]}`, "valid", echo.MIMEApplicationJSON)
	if response.Code != http.StatusForbidden || store.calls != 0 {
		t.Fatalf("revoked session reached telemetry storage: %d, %d", response.Code, store.calls)
	}
}

func TestTelemetryHTTPRateLimitPreservesRetryAndRecovers(t *testing.T) {
	app, store := newTelemetryApp(t)
	body := `{"events":[` + validTelemetryEvent + `]}`
	for range 5 {
		response := telemetryRequest(app, body, "valid", echo.MIMEApplicationJSON)
		if response.Code != http.StatusNoContent {
			t.Fatalf("ordinary batch rejected: %d %s", response.Code, response.Body.String())
		}
	}
	response := telemetryRequest(app, body, "valid", echo.MIMEApplicationJSON)
	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") != "60" || store.calls != 5 {
		t.Fatalf("rate rejection = %d, retry %s, storage calls %d",
			response.Code, response.Header().Get("Retry-After"), store.calls)
	}
	app.clock.now = app.clock.now.Add(time.Minute)
	response = telemetryRequest(app, body, "valid", echo.MIMEApplicationJSON)
	if response.Code != http.StatusNoContent || store.calls != 6 {
		t.Fatalf("upload failed after retry interval: %d, storage calls %d", response.Code, store.calls)
	}
}

func newTelemetryApp(t *testing.T) (*sessionApp, *telemetryRecorder) {
	t.Helper()
	app := newSessionApp(t)
	store := &telemetryRecorder{}
	j := jwt.NewJWT(app.clock, []byte("session-test-secret"), 15*time.Minute, 720*time.Hour)
	router := me.NewMux(app.store, app.clock)
	router.SetTelemetryStore(store)
	log := logrus.New()
	log.SetOutput(io.Discard)
	app.echo = webapi.NewEcho("", validator.New(), j, app.store, webapi.EchoRouters{
		Swagger:    func(c *echo.Context) error { return c.NoContent(http.StatusNoContent) },
		AuthRouter: auth.NewMux(app.store, app.clock, j), MeRouter: router,
	}, log, false)
	return app, store
}

func telemetryRequest(app *sessionApp, body, authToken, contentType string) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/me/telemetry", strings.NewReader(body))
	if authToken == "valid" {
		authToken = app.store.user.Auth.Token
	}
	if authToken != "" {
		request.Header.Set(echo.HeaderAuthorization, "Bearer "+authToken)
	}
	request.Header.Set(echo.HeaderContentType, contentType)
	response := httptest.NewRecorder()
	app.echo.ServeHTTP(response, request)
	return response
}

func (s *telemetryRecorder) Save(ctx context.Context, userID id.ID, events []telemetry.Event, receivedAt time.Time) error {
	s.calls++
	s.ctx, s.userID, s.events, s.receivedAt = ctx, userID, events, receivedAt
	return s.err
}

type telemetryRecorder struct {
	calls      int
	ctx        context.Context
	userID     id.ID
	events     []telemetry.Event
	receivedAt time.Time
	err        error
}
