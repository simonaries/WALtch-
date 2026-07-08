package cmd

import (
	"encoding/json"
)

// jsonMarshalIndent is a small wrapper for testability.
func jsonMarshalIndent(v interface{}) ([]byte, error) {
	return json.MarshalIndent(v, "", "  ")
}
