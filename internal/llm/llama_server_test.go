package llm

import (
	"encoding/binary"
	"slices"
	"strings"
	"testing"
)

// procArgs builds a KERN_PROCARGS2 block like the kernel does.
func procArgs(executable string, args, env []string) []byte {
	raw := binary.NativeEndian.AppendUint32(nil, uint32(len(args)))
	raw = append(raw, executable...)
	raw = append(raw, 0, 0, 0, 0)
	for _, value := range append(slices.Clone(args), env...) {
		raw = append(raw, value...)
		raw = append(raw, 0)
	}
	return raw
}

func TestParseProcessArguments(t *testing.T) {
	args := []string{"/Applications/Ollama.app/Contents/Resources/llama-server", "--port", "62570", ""}
	complete := procArgs(args[0], args, nil)
	tests := []struct {
		name    string
		raw     []byte
		want    []string
		wantErr bool
	}{
		{"argv without env", procArgs(args[0], args, []string{"HOME=/Users/me"}), args, false},
		{"too short", []byte{1, 0}, nil, true},
		{"unterminated path", binary.NativeEndian.AppendUint32(nil, 1), nil, true},
		{"fewer arguments than argc", complete[:len(complete)-2], nil, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseProcessArguments(test.raw)
			if (err != nil) != test.wantErr {
				t.Fatalf("err = %v, want error %v", err, test.wantErr)
			}
			if !slices.Equal(got, test.want) {
				t.Errorf("args = %q, want %q", got, test.want)
			}
		})
	}
}

func TestParseLlamaServerArgs(t *testing.T) {
	const model = "/Users/me/.ollama/models/blobs/sha256-7470"
	tests := []struct {
		args   string
		want   llamaServer
		wantOK bool
	}{
		{"llama-server --model " + model + " --port 62570 --host 127.0.0.1 --no-webui -c 4096", llamaServer{Port: 62570, Model: model}, true},
		{"llama-server --model " + model + " --port 8080 --host localhost", llamaServer{Port: 8080, Model: model}, true},
		// llama-server binds to loopback by default.
		{"llama-server --model " + model + " --port 8080", llamaServer{Port: 8080, Model: model}, true},
		{"llama-server --model " + model + " --port 8080 --host 0.0.0.0", llamaServer{}, false},
		{"llama-server --model " + model + " --port 70000", llamaServer{}, false},
		{"llama-server --model " + model + " --port", llamaServer{}, false},
		{"llama-server --port 8080", llamaServer{}, false},
	}
	for _, test := range tests {
		t.Run(test.args, func(t *testing.T) {
			got, ok := parseLlamaServerArgs(strings.Fields(test.args))
			if got != test.want || ok != test.wantOK {
				t.Errorf("parseLlamaServerArgs() = %+v, %v; want %+v, %v", got, ok, test.want, test.wantOK)
			}
		})
	}
}

// Runs the real sysctl calls; whether a runner is found depends on this Mac.
func TestFindLlamaServers(t *testing.T) {
	servers, err := findLlamaServers()
	if err != nil {
		t.Fatal(err)
	}
	for _, server := range servers {
		if server.Port == 0 || server.Model == "" {
			t.Errorf("server = %+v, want port and model", server)
		}
	}
}
