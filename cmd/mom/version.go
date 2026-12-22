package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"mom/internal/version"
)

// newVersionCmd wires "mom version".
func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the mom version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "mom %s\n", version.String())
			return err
		},
	}
}
