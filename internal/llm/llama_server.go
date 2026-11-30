package llm

/*
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#include <sys/sysctl.h>

// Writes up to capacity PIDs of the current user's processes whose executable
// is named name and returns their count, or -1 when sysctl fails.
static int findUserProcesses(const char *name, pid_t *pids, int capacity) {
	int mib[] = {CTL_KERN, KERN_PROC, KERN_PROC_UID, (int)getuid()};
	size_t size;
	if (sysctl(mib, 4, NULL, &size, NULL, 0) != 0) {
		return -1;
	}
	struct kinfo_proc *processes = malloc(size);
	if (processes == NULL) {
		return -1;
	}
	if (sysctl(mib, 4, processes, &size, NULL, 0) != 0) {
		free(processes);
		return -1;
	}
	int found = 0;
	for (size_t i = 0; i < size / sizeof(struct kinfo_proc) && found < capacity; i++) {
		if (strncmp(processes[i].kp_proc.p_comm, name, MAXCOMLEN) == 0) {
			pids[found++] = processes[i].kp_proc.p_pid;
		}
	}
	free(processes);
	return found;
}

// Copies the KERN_PROCARGS2 block of pid (argc, executable path, argv, env)
// into buffer; size is its capacity in and the length out. A NULL buffer only
// reports the size needed.
static int readProcessArguments(pid_t pid, char *buffer, size_t *size) {
	int mib[] = {CTL_KERN, KERN_PROCARGS2, pid};
	return sysctl(mib, 3, buffer, size, NULL, 0);
}
*/
import "C"

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"unsafe"
)

// llamaServer is a llama.cpp server that Ollama runs for one loaded model.
// Its port is only in the process arguments, so they are read from the kernel.
type llamaServer struct {
	Port  int
	Model string // path of the GGUF blob it serves
}

// maxLlamaServers bounds the process lookup.
// shortcut: runners beyond 32 are ignored; raise it if Ollama ever loads that many models.
const maxLlamaServers = 32

// findLlamaServers lists the llama-server processes of the current user that
// listen on loopback. Processes that exit while being read are skipped.
func findLlamaServers() ([]llamaServer, error) {
	name := C.CString("llama-server")
	defer C.free(unsafe.Pointer(name))
	pids := make([]C.pid_t, maxLlamaServers)
	count := C.findUserProcesses(name, &pids[0], C.int(len(pids)))
	if count < 0 {
		return nil, errors.New("list llama-server processes: sysctl KERN_PROC_UID failed")
	}
	var servers []llamaServer
	for _, pid := range pids[:count] {
		raw, err := readProcessArguments(pid)
		// A runner that exited since the listing (model unloaded) is normal;
		// any runner that matters is read again on the next poll.
		if err != nil {
			continue
		}
		args, err := parseProcessArguments(raw)
		if err != nil {
			return nil, fmt.Errorf("llama-server %d: %w", pid, err)
		}
		if server, ok := parseLlamaServerArgs(args); ok {
			servers = append(servers, server)
		}
	}
	return servers, nil
}

// readProcessArguments fails when the process has exited since it was listed.
func readProcessArguments(pid C.pid_t) ([]byte, error) {
	var size C.size_t
	if C.readProcessArguments(pid, nil, &size) != 0 {
		return nil, fmt.Errorf("sysctl KERN_PROCARGS2 size of %d failed", pid)
	}
	if size == 0 {
		return nil, fmt.Errorf("sysctl KERN_PROCARGS2 of %d: no arguments", pid)
	}
	buffer := make([]byte, size)
	if C.readProcessArguments(pid, (*C.char)(unsafe.Pointer(&buffer[0])), &size) != 0 {
		return nil, fmt.Errorf("sysctl KERN_PROCARGS2 of %d failed", pid)
	}
	return buffer[:size], nil
}

// parseProcessArguments returns argv from a KERN_PROCARGS2 block: a 32-bit
// argc, the executable path, NUL padding, then argc NUL-terminated strings.
func parseProcessArguments(raw []byte) ([]string, error) {
	if len(raw) < 4 {
		return nil, errors.New("process arguments: too short")
	}
	argc := int(binary.NativeEndian.Uint32(raw))
	rest := raw[4:]
	end := bytes.IndexByte(rest, 0)
	if end < 0 {
		return nil, errors.New("process arguments: unterminated executable path")
	}
	rest = rest[end:]
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	args := make([]string, 0, argc)
	for len(args) < argc {
		end := bytes.IndexByte(rest, 0)
		if end < 0 {
			return nil, fmt.Errorf("process arguments: %d of %d arguments", len(args), argc)
		}
		args = append(args, string(rest[:end]))
		rest = rest[end+1:]
	}
	return args, nil
}

// parseLlamaServerArgs reads --model, --port and --host from argv. Only a
// server bound to loopback is accepted; llama-server binds there by default.
func parseLlamaServerArgs(args []string) (llamaServer, bool) {
	var server llamaServer
	host := "127.0.0.1"
	for i := 1; i+1 < len(args); i++ {
		value := args[i+1]
		switch args[i] {
		case "--model":
			server.Model = value
		case "--host":
			host = value
		case "--port":
			port, err := strconv.ParseUint(value, 10, 16)
			if err != nil {
				return llamaServer{}, false
			}
			server.Port = int(port)
		}
	}
	if host != "127.0.0.1" && host != "localhost" || server.Port == 0 || server.Model == "" {
		return llamaServer{}, false
	}
	return server, true
}
