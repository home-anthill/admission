package validators

import (
	"admission/api"
	"admission/models"

	"github.com/go-playground/validator/v10"
)

func validateFeatureReq(sl validator.StructLevel) {
	feature := sl.Current().Interface().(api.FeatureReq)
	if feature.Type != models.Sensor {
		return
	}
	if sl.Validator().Var(feature.Name, "required,min=2,max=20,alphanum") != nil {
		return
	}
	// Keep aligned with register/src/models/feature_name.rs (FeatureName::from_str).
	switch feature.Name {
	case "pm1", "pm25", "pm4", "pm10", "vocIndex", "noxIndex",
		"temperatureStatus", "temperature", "humidity", "light", "motion",
		"airquality", "airpressure", "iaq", "voc", "eco2", "altitude", "co2",
		"level", "ph", "online", "mode":
		return
	default:
		sl.ReportError(feature.Name, "name", "Name", "sensor_name", "")
	}
}
