// Package deploy holds the systemd template shared by all builds.
package deploy

import _ "embed"

//go:embed orbitops.service
var ServiceUnit string
