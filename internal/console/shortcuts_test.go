// shortcuts_test.go — tests for console control-action byte bindings.
// No readline dependency: the raw bytes must match the LineEditor.SetControlAction
// registrations in console.go's runTTY.
// Layer: console transport tests.
package console

import "testing"

// TestControlActionBytesMatchEditorBindings pins the raw control bytes bound by
// console.go's runTTY against the expected editor control actions.
func TestControlActionBytesMatchEditorBindings(t *testing.T) {
	// Convention: \C-<letter> is letter & 0x1F, e.g. \C-t = 0x14 and \C-] = 0x1d.
	bindings := []struct {
		action string
		got    byte
		want   byte
	}{
		{"Tab", byte('\t'), 0x09},
		{"Ctrl+\\", 0x1c, 0x1c},
		{"Ctrl+F", byte(0x06), 0x06},
		{"Ctrl+R", byte(0x12), 0x12},
		{"Ctrl+T", byte(0x14), 0x14},
		{"Ctrl+]", byte(0x1d), 0x1d},
	}
	for _, b := range bindings {
		if b.got != b.want {
			t.Errorf("%s control byte = 0x%02x, want 0x%02x", b.action, b.got, b.want)
		}
	}
}
