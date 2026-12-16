package provider

import (
	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

type ModelReference struct {
	ID         string
	Name       string
	Definition config.ModelDefinition
}

type Request struct {
	Model           ModelReference
	Messages        []session.Message
	Tools           []tools.OpenAITool
	Stream          bool
	ReasoningLevel  string
	ProviderOptions map[string]any
}

type Protocol interface {
	ID() string
	Validate(Request) error
	Lower(Request) (any, error)
}
