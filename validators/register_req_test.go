package validators

import (
	"admission/api"
	"admission/models"
	"strings"
	"testing"

	"github.com/go-playground/validator/v10"
)

func validRegisterRequest() api.DeviceRegisterReq {
	return api.DeviceRegisterReq{
		Mac: "aA:bb:CC:dd:EE:ff", Manufacturer: "Example Inc.", Model: "sensor-v1",
		APIToken: "473a4861-632b-4915-b01e-cf1d418966c6",
		Features: []api.FeatureReq{{Type: models.Sensor, Name: "temperature", Enable: true,
			Order: 1, Unit: "°C", Spec: api.SpecReq{Format: models.Bool}}},
	}
}

func TestRegistrationDownstreamRestrictions(t *testing.T) {
	validate := validator.New()
	RegisterValidations(validate)
	tests := []struct {
		name   string
		change func(*api.DeviceRegisterReq)
	}{
		{"unknown sensor", func(r *api.DeviceRegisterReq) { r.Features[0].Name = "unknownSensor" }},
		{"case sensitive sensor", func(r *api.DeviceRegisterReq) { r.Features[0].Name = "Temperature" }},
		{"controller name on sensor", func(r *api.DeviceRegisterReq) { r.Features[0].Name = "setpoint" }},
		{"hyphenated mac", func(r *api.DeviceRegisterReq) { r.Mac = "AA-BB-CC-DD-EE-FF" }},
		{"eui64 mac", func(r *api.DeviceRegisterReq) { r.Mac = "AA:BB:CC:DD:EE:FF:00:11" }},
		{"unicode model", func(r *api.DeviceRegisterReq) { r.Model = "Modèle" }},
		{"unicode manufacturer", func(r *api.DeviceRegisterReq) { r.Manufacturer = "Société" }},
		{"newline model", func(r *api.DeviceRegisterReq) { r.Model = "model\n" }},
		{"tab manufacturer", func(r *api.DeviceRegisterReq) { r.Manufacturer = "maker\t" }},
		{"delete character", func(r *api.DeviceRegisterReq) { r.Model = "model\x7f" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request := validRegisterRequest()
			tt.change(&request)
			if err := validate.Struct(request); err == nil {
				t.Fatal("input rejected by register must be rejected by admission")
			}
		})
	}
	for _, name := range strings.Fields("pm1 pm25 pm4 pm10 vocIndex noxIndex temperatureStatus temperature humidity light motion airquality airpressure iaq voc eco2 altitude co2 level ph online mode irCapture") {
		t.Run("supported/"+name, func(t *testing.T) {
			request := validRegisterRequest()
			request.Features[0].Name = name
			if name == "online" {
				request.Features[0].Channel = &name
			}
			if err := validate.Struct(request); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("controller names remain unrestricted", func(t *testing.T) {
		request := validRegisterRequest()
		request.Features[0].Type = models.Controller
		request.Features[0].Name = "fanSpeed"
		if err := validate.Struct(request); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRegistrationFeatureDisplayNames(t *testing.T) {
	validate := validator.New()
	RegisterValidations(validate)
	for _, test := range []struct {
		label string
		valid bool
	}{
		{"RoomTemperature2", true},
		{strings.Repeat("a", 20), true},
		{"", false},
		{"a", false},
		{strings.Repeat("a", 21), false},
		{"Room Temperature", false},
		{"Room-Temperature", false},
	} {
		t.Run(test.label, func(t *testing.T) {
			request := validRegisterRequest()
			request.Features[0].DisplayName = &test.label
			err := validate.Struct(request)
			if (err == nil) != test.valid {
				t.Fatalf("validation for %q: %v", test.label, err)
			}
		})
	}
}

func TestRegistrationFeatureChannels(t *testing.T) {
	validate := validator.New()
	RegisterValidations(validate)
	request := validRegisterRequest()
	ambient := "ambientTemperature"
	external := "externalTemperature"
	request.Features[0].Channel = &ambient
	second := request.Features[0]
	second.Channel = &external
	request.Features = append(request.Features, second)
	if err := validate.Struct(request); err != nil {
		t.Fatalf("same-name features with separate channels rejected: %v", err)
	}

	request.Features[1].Channel = &ambient
	if err := validate.Struct(request); err == nil {
		t.Fatal("duplicate channel accepted")
	}
}

func TestRegistrationRejectsMultipleOnlineFeatures(t *testing.T) {
	validate := validator.New()
	RegisterValidations(validate)
	request := validRegisterRequest()
	request.Features[0].Name = "online"
	firstChannel := "online"
	request.Features[0].Channel = &firstChannel
	if err := validate.Struct(request); err != nil {
		t.Fatalf("single online feature rejected: %v", err)
	}

	duplicate := request.Features[0]
	duplicate.Order = 2
	duplicate.Enable = false
	request.Features = append(request.Features, duplicate)
	err := validate.Struct(request)
	validationErrors, ok := err.(validator.ValidationErrors)
	if !ok || len(validationErrors) != 1 || validationErrors[0].Tag() != "unique_online" {
		t.Fatalf("expected duplicate online error, got %v", err)
	}
}

func TestRegistrationOnlineRequiresOnlineChannel(t *testing.T) {
	validate := validator.New()
	RegisterValidations(validate)
	wrong := "heartbeat"
	for _, channel := range []*string{nil, &wrong} {
		request := validRegisterRequest()
		request.Features[0].Name = "online"
		request.Features[0].Channel = channel
		err := validate.Struct(request)
		validationErrors, ok := err.(validator.ValidationErrors)
		if !ok || len(validationErrors) != 1 || validationErrors[0].Tag() != "online_channel" {
			t.Fatalf("expected online channel error, got %v", err)
		}
	}
}
