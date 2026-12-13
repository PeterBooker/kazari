// Package deploy carries the files an instance starts from, so that kazari init writes
// the configuration, the dotenv file and the systemd unit this directory ships.
package deploy

import _ "embed"

//go:embed kazari.yaml
var Config []byte

//go:embed kazari.env.example
var Env []byte

//go:embed kazari.service
var Unit []byte
