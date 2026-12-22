package main

import (
	"errors"
	"testing"
)

func TestRestartLaunchAgent(t *testing.T) {
	const momBin = "/home/someone/.local/bin/mom"
	loaded := "\tprogram = " + momBin + "\n"

	tests := []struct {
		name        string
		description string
		printErr    error
		want        bool
	}{
		{name: "agent runs this binary", description: loaded, want: true},
		{name: "agent runs another binary", description: "\tprogram = " + momBin + "-old\n", want: false},
		{name: "no agent loaded", printErr: errors.New("not found"), want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			kickstarted := false
			launchctl := func(args ...string) ([]byte, error) {
				if args[0] == "kickstart" {
					kickstarted = true
					return nil, nil
				}
				return []byte(test.description), test.printErr
			}

			got := restartLaunchAgent(momBin, launchctl)

			if got != test.want || kickstarted != test.want {
				t.Errorf("restarted = %v, kickstarted = %v; want %v", got, kickstarted, test.want)
			}
		})
	}
}
