package tools_test

import (
	"strings"

	"github.com/nvlannasik/nightjar/pkg/response"
)

func responseMarshal(v any) ([]byte, error) { return response.Marshal(v) }

func contains(s, sub string) bool { return strings.Contains(s, sub) }
