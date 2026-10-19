package api

import (
	"reflect"
	"strings"
	"testing"

	"github.com/go-playground/validator/v10"
)

func TestRegistrationModelNames(t *testing.T) {
	field, _ := reflect.TypeOf(DeviceRegisterReq{}).FieldByName("Model")
	validate := validator.New()
	for _, model := range []string{"lux-temp-hum", "motion", "airquality-airpressure", "ph", "water-level", "ac-lg", "ac-beko", "thermostat", strings.Repeat("a", 50)} {
		t.Run(model, func(t *testing.T) {
			if err := validate.Var(model, field.Tag.Get("validate")); err != nil {
				t.Fatalf("supported model rejected: %v", err)
			}
		})
	}
	for _, model := range []string{"", "a", strings.Repeat("a", 51)} {
		if err := validate.Var(model, field.Tag.Get("validate")); err == nil {
			t.Errorf("invalid model %q accepted", model)
		}
	}
}
