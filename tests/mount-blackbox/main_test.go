package main

import "testing"

func TestSelectWsfsBinary(t *testing.T) {
	tests := []struct {
		name      string
		flagValue string
		flagSet   bool
		envValue  string
		want      string
		wantErr   bool
	}{
		{name: "default", flagValue: "wsfs", want: "wsfs"},
		{name: "explicit flag", flagValue: "/build/wsfs", flagSet: true, want: "/build/wsfs"},
		{name: "environment", flagValue: "wsfs", envValue: "/build/env-wsfs", want: "/build/env-wsfs"},
		{name: "conflict", flagValue: "/build/wsfs", flagSet: true, envValue: "/build/env-wsfs", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := selectWsfsBinary(test.flagValue, test.flagSet, test.envValue)
			if test.wantErr {
				if err == nil {
					t.Fatal("selectWsfsBinary unexpectedly succeeded")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Fatalf("selectWsfsBinary = %q, want %q", got, test.want)
			}
		})
	}
}
