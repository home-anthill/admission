package validators_test

import (
	"admission/initialization"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.uber.org/zap"
)

func TestInvalidRegistrationRejectedBeforeDependencies(t *testing.T) {
	// A disconnected client makes accidental database access fail immediately.
	client, err := mongo.Connect(options.Client().ApplyURI("mongodb://localhost:27017"))
	if err != nil {
		t.Fatal(err)
	}
	if err = client.Disconnect(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("API_TOKEN_HASH_SECRET", "")
	t.Setenv("GRPC_URL", "127.0.0.1:1")
	t.Setenv("HTTP_SENSOR_SERVER", "http://127.0.0.1")
	t.Setenv("HTTP_SENSOR_PORT", "1")
	router := gin.New()
	initialization.RegisterRoutes(router, zap.NewNop().Sugar(), validator.New(), client)
	for _, tt := range []struct{ name, field, value string }{
		{"duplicate online", "duplicateOnline", ""},
		{"unknown sensor", "sensorName", "unknownSensor"},
		{"wrong sensor case", "sensorName", "Temperature"},
		{"alternate MAC", "mac", "AA-BB-CC-DD-EE-FF"},
		{"non ASCII model", "model", "Modèle"},
		{"control character", "manufacturer", "Maker\nInc"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			payload := map[string]any{
				"mac": "AA:BB:CC:DD:EE:FF", "model": "model-v1", "manufacturer": "Maker Inc",
				"apiToken": "473a4861-632b-4915-b01e-cf1d418966c6",
				"features": []any{
					map[string]any{"type": "controller", "name": "on", "enable": true, "order": 1, "unit": "-", "spec": map[string]any{"format": "bool"}},
					map[string]any{"type": "sensor", "name": "online", "channel": "online", "enable": true, "order": 2, "unit": "-", "spec": map[string]any{"format": "bool"}},
				},
			}
			if tt.field == "duplicateOnline" {
				features := payload["features"].([]any)
				payload["features"] = append(features, features[1])
			} else if tt.field == "sensorName" {
				payload["features"].([]any)[1].(map[string]any)["name"] = tt.value
			} else {
				payload[tt.field] = tt.value
			}
			body, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/admission/register", bytes.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("expected validation failure before dependencies, got %d: %s", recorder.Code, recorder.Body.String())
			}
		})
	}
}
