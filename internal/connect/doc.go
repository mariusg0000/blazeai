// Package connect adds a model source to the configuration through one
// interactive flow shared by first-run and the console `/connect` command.
//
// WHAT: Run shows the source menu (catalog provider, local server, custom
// endpoint), drives the chosen path through a Prompter, verifies the new model
// with one real streaming request, saves the config, and returns the display
// model id.
// HOW: Local servers are probed for models, declared capabilities and context
// size; nothing is saved unless the verification request succeeds and reports
// usage. The config is only mutated after verification, on success.
// See specs/providers/connect.md.
package connect
