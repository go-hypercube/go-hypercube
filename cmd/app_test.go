package cmd

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCommandArgumentSnapshots(t *testing.T) {
	input := []string{"--user", "alice"}
	scope := NewAppForCmd(&Options{Args: input})
	input[1] = "bob"
	require.Equal(t, []string{"--user", "alice"}, scope.Args())
	output := scope.Args()
	output[1] = "mallory"
	require.Equal(t, []string{"--user", "alice"}, scope.Args())
}
