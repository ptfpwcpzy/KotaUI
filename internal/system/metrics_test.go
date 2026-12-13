package system

import "testing"

// 27：CPU 计数器异常时钳制，不下溢出天文数字。
func TestCPUPercentFromClamps(t *testing.T) {
	if got := cpuPercentFrom(1000, 500, 1100, 550); got != 50 {
		t.Fatalf("normal = %v, want 50", got)
	}
	if got := cpuPercentFrom(1000, 500, 1100, 5000); got != 0 {
		t.Fatalf("idle delta > total delta = %v, want 0", got)
	}
	if got := cpuPercentFrom(1000, 500, 900, 400); got != 0 {
		t.Fatalf("counter reset = %v, want 0", got)
	}
	if got := cpuPercentFrom(1000, 500, 1100, 400); got != 100 {
		t.Fatalf("idle went backwards = %v, want 100", got)
	}
}
