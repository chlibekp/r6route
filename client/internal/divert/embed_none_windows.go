//go:build windows && !windivert_embed

package divert

var (
	embeddedDLL     []byte
	embeddedSys     []byte
	embeddedVersion = ""
)
