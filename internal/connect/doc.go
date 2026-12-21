// Package connect adds a model source to the configuration through one
// interactive flow shared by first-run and the console `/connect` command.
//
// The local-server path probes models and verifies the chosen model with one
// real streaming request that reports usage; nothing is saved unless that
// request succeeds. The catalog and custom-endpoint paths list models via
// the API and save without streaming verification.
package connect
