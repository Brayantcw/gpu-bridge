// Package mnist defines the storage and invocation contract of the deployed trainer.
package mnist

import (
	"encoding/hex"
	"encoding/json"
	"strings"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
)

const (
	Format      = "mnist"
	DataVolume  = "gpu-bridge-mnist-data-v1"
	ModelVolume = "gpu-bridge-mnist-models-v1"
	Digest      = "731c5ac602752760c8e48fbffcf8c3b850d9dc2a2aedcf2cc48468fc17b673d1"
)

type Request struct {
	Run    string `json:"run"`
	SHA256 string `json:"sha256"`
	Epochs int32  `json:"epochs"`
}

func Parse(value any) *api.TrainingResult {
	raw, ok := value.(string)
	var result api.TrainingResult
	if !ok || len(raw) > 1024 || json.Unmarshal([]byte(raw), &result) != nil ||
		!strings.Contains(result.Device, "T4") || result.Samples != 10000 ||
		result.Correct < 0 || result.Correct > result.Samples || result.Epochs < 1 || result.Epochs > 5 {
		return nil
	}
	if digest, err := hex.DecodeString(result.SHA256); err != nil || len(digest) != 32 {
		return nil
	}
	return &result
}
