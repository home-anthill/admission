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

func TestRegistrationFeatureNames(t *testing.T) {
	field, ok := reflect.TypeOf(FeatureReq{}).FieldByName("Name")
	if !ok {
		t.Fatal("FeatureReq.Name missing")
	}
	validate := validator.New()
	for _, name := range []string{"temperature", "online", "on", "fanSpeed", "temperatureStatus", strings.Repeat("a", 20)} {
		t.Run("accept/"+name, func(t *testing.T) {
			if err := validate.Var(name, field.Tag.Get("validate")); err != nil {
				t.Fatalf("supported feature name %q rejected: %v", name, err)
			}
		})
	}
	for _, name := range []string{"", "a", strings.Repeat("a", 21), "humidity-status", "temperature-status", "temperature_status", "Temperature-status", "temperature/status", "temperature+status", "temperature status"} {
		t.Run("reject/"+name, func(t *testing.T) {
			if err := validate.Var(name, field.Tag.Get("validate")); err == nil {
				t.Fatalf("invalid feature name %q accepted", name)
			}
		})
	}
}

func TestRegistrationMACAddresses(t *testing.T) {
	field, ok := reflect.TypeOf(DeviceRegisterReq{}).FieldByName("Mac")
	if !ok {
		t.Fatal("DeviceRegisterReq.Mac missing")
	}
	validate := validator.New()
	for _, mac := range []string{"AA:BB:CC:DD:EE:FF", "aa:bb:cc:dd:ee:ff", "aA:bB:cC:dD:eE:fF", "00:00:00:00:00:00"} {
		t.Run("accept/"+mac, func(t *testing.T) {
			if err := validate.Var(mac, field.Tag.Get("validate")); err != nil {
				t.Fatalf("valid MAC rejected: %v", err)
			}
		})
	}
	for _, mac := range []string{"", "AA-BB-CC-DD-EE-FF", "aabb.ccdd.eeff", "AA:BB:CC:DD:EE:FF:00:11", "AA:BB:CC:DD:EE", "A:BB:CC:DD:EE:FF", "AA:BB:CC:DD:EE:GG", " AA:BB:CC:DD:EE:FF", "AA:BB:CC:DD:EE:FF "} {
		t.Run("reject/"+mac, func(t *testing.T) {
			if err := validate.Var(mac, field.Tag.Get("validate")); err == nil {
				t.Fatalf("invalid MAC %q accepted", mac)
			}
		})
	}
}

func TestRegistrationPrintableText(t *testing.T) {
	validate := validator.New()
	for _, name := range []string{"Model", "Manufacturer"} {
		field, ok := reflect.TypeOf(DeviceRegisterReq{}).FieldByName(name)
		if !ok {
			t.Fatalf("missing field %s", name)
		}
		t.Run(name, func(t *testing.T) {
			for _, text := range []string{"Example Inc. ~", strings.Repeat("a", 50)} {
				if err := validate.Var(text, field.Tag.Get("validate")); err != nil {
					t.Fatalf("printable text rejected: %v", err)
				}
			}
			for _, text := range []string{"Modèle", "Maker\x00", "Maker\t", "Maker\n", "Maker\x7f", strings.Repeat("a", 51)} {
				if err := validate.Var(text, field.Tag.Get("validate")); err == nil {
					t.Fatalf("invalid text %q accepted", text)
				}
			}
		})
	}
}
