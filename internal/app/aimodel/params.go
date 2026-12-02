package aimodel

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
)

// validateParams allows only known keys with bounded values.
func validateParams(p map[string]any) (string, error) {
	if err := ValidateDefaultParams(p); err != nil {
		return "", err
	}
	if p == nil {
		return "{}", nil
	}
	b, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ValidateDefaultParams also protects runtime reads of records written by older
// versions: integer values must be checked before conversion to request fields.
func ValidateDefaultParams(p map[string]any) error {
	num := func(k string, min, max float64, integer bool) error {
		v, ok := p[k]
		if !ok {
			return nil
		}
		f, ok := v.(float64)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) || f < min || f > max || (integer && math.Trunc(f) != f) {
			kind := "number"
			if integer {
				kind = "integer"
			}
			return newErr(http.StatusUnprocessableEntity, "params_out_of_range",
				fmt.Sprintf("%s must be a finite %s in [%v, %v]", k, kind, min, max))
		}
		return nil
	}
	for k := range p {
		switch k {
		case "temperature", "max_output_tokens", "timeout_ms", "reasoning_effort":
		default:
			return newErr(http.StatusUnprocessableEntity, "params_unknown_key", "unknown param: "+k)
		}
	}
	if err := num("temperature", 0, 2, false); err != nil {
		return err
	}
	if err := num("max_output_tokens", 1, 200000, true); err != nil {
		return err
	}
	if err := num("timeout_ms", 1000, 600000, true); err != nil {
		return err
	}
	if v, ok := p["reasoning_effort"]; ok {
		s, _ := v.(string)
		if s != "low" && s != "medium" && s != "high" {
			return newErr(http.StatusUnprocessableEntity, "params_out_of_range", "reasoning_effort must be low|medium|high")
		}
	}
	return nil
}
