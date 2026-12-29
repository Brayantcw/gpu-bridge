package mnist

import (
	"fmt"
	"testing"
)

func TestTrainingReport(t *testing.T) {
	report := func(correct int, hash string) string {
		return fmt.Sprintf(`{"device":"Tesla T4","epochs":3,"samples":10000,"correct":%d,"sha256":"%s"}`, correct, hash)
	}
	if Parse(report(10001, Digest)) != nil || Parse(report(9550, "invalid")) != nil {
		t.Fatal("accepted impossible metrics or invalid model digest")
	}
	if result := Parse(report(9550, Digest)); result == nil || result.Correct != 9550 {
		t.Fatal("lost training result")
	}
}
