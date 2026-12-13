package providerconfig

import (
	"encoding/json"
	"testing"
)

func TestCompatModelPricesValidate(t *testing.T) {
	base := `{"schema_version":1,"base_url":"https://api.fireworks.ai/inference/v1","display_name":"F","host_kind":"fireworks","dialect":{},`
	cases := []struct {
		tail string
		ok   bool
	}{
		{`"price_source":"operator","model_prices":{"a/b":{"input_per_million":"0.1","output_per_million":"0"}}}`, true},
		{`"price_source":"operator","operator_price":{"input_per_million":"1","output_per_million":"2"},"model_prices":{"a/b":{"input_per_million":"0.1","output_per_million":"0"}}}`, true},
		{`"price_source":"operator"}`, false},
		{`"price_source":"unpriced","model_prices":{"a/b":{"input_per_million":"0.1","output_per_million":"0"}}}`, false},
		{`"price_source":"operator","model_prices":{"*":{"input_per_million":"0.1","output_per_million":"0"}}}`, false},
		{`"price_source":"operator","model_prices":{"a b":{"input_per_million":"0.1","output_per_million":"0"}}}`, false},
		{`"price_source":"operator","model_prices":{"a/b":{"input_per_million":"-1","output_per_million":"0"}}}`, false},
	}
	for i, c := range cases {
		_, err := DecodeCompatSettings(json.RawMessage(base + c.tail))
		if (err == nil) != c.ok {
			t.Errorf("case %d: err %v, want ok=%v", i, err, c.ok)
		}
	}
}
