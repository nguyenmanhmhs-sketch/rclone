//go:build !windows

package main

// statusColorLabel maps Tray color tokens to human-readable status labels for non-Windows builds.
func statusColorLabel(colorName string) string {
	switch colorName {
	case "red", "yellow", "blue", "green":
		return colorName
	default:
		return "gray"
	}
}
