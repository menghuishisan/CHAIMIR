package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"chaimir/pkg/jsonvalue"
)

// RuntimeExecutionDigest identifies the unmaterialized execution contract tested for an image.
// Display names, catalog switches and per-composition parameters are not part of this identity.
func RuntimeExecutionDigest(eco string, level int16, spec AdapterSpec, capabilityImpl, pluginRef string) (string, error) {
	raw, err := jsonvalue.Canonical(struct {
		Eco            string      `json:"eco"`
		AdapterLevel   int16       `json:"adapter_level"`
		AdapterSpec    AdapterSpec `json:"adapter_spec"`
		CapabilityImpl string      `json:"capability_impl"`
		PluginRef      string      `json:"plugin_ref"`
	}{strings.ToLower(strings.TrimSpace(eco)), level, spec, strings.TrimSpace(capabilityImpl), strings.TrimSpace(pluginRef)})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}
