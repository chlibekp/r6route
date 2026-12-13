//go:build windows && windivert_embed

package divert

import _ "embed"

// Built by CI with -tags windivert_embed after downloading the official
// WinDivert release into internal/divert/assets (see .github/workflows).

//go:embed assets/WinDivert.dll
var embeddedDLL []byte

//go:embed assets/WinDivert64.sys
var embeddedSys []byte

const embeddedVersion = "2.2.2"
