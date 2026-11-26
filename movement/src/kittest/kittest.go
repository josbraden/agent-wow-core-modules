// Code synced from shared/src/kittest by scripts/sync.sh. DO NOT EDIT.

// Package kittest checks a module package with agent-wow's own validator.
package kittest

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

	"agentwow-core/movement/src/wow"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// Module describes the expected manifest of one module directory.
type Module struct {
	Dir, Name    string
	Requires     []string // sibling module directories that must load too
	File         protoreflect.FileDescriptor
	RPC          map[string]string
	Packet       string
	BeforeLogout string
}

// CheckManifest loads the module the way agent-wow does at startup and checks
// it against the generated bindings. It returns the subscribed packet labels.
func CheckManifest(t *testing.T, m Module) []string {
	t.Helper()
	root := t.TempDir()
	install := func(name, dir string) {
		dst := filepath.Join(root, name)
		if err := os.Mkdir(dst, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"module.yaml", "compose.yaml", "module.pb"} {
			b, err := os.ReadFile(filepath.Join(dir, f))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dst, f), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	install(m.Name, m.Dir)
	for _, dep := range m.Requires {
		install(dep, filepath.Join(m.Dir, "..", dep))
	}
	reg, err := moddisc.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	def, ok := reg.Lookup(m.Name)
	if !ok {
		t.Fatalf("module %s did not load", m.Name)
	}
	man := def.Manifest()
	if len(man.RPC) != len(m.RPC) {
		t.Errorf("manifest has %d methods, want %d", len(man.RPC), len(m.RPC))
	}
	for alias, path := range m.RPC {
		if got, ok := def.RPC(alias); !ok || got.Path() != path {
			t.Errorf("rpc %s maps to %q, want %s", alias, got.Path(), path)
		}
	}
	var packets []string
	for key := range man.Packets {
		packets = append(packets, key)
		if got, ok := def.Packet(uint16(wow.Op(key))); !ok || got.Path() != m.Packet {
			t.Errorf("packet %s is not routed to %s", key, m.Packet)
		}
	}
	sort.Strings(packets)
	if m.BeforeLogout != "" {
		if got, ok := def.BeforeLogout(); !ok || got.Path() != m.BeforeLogout {
			t.Errorf("before_logout is not mapped to %s", m.BeforeLogout)
		}
	}
	body, err := os.ReadFile(filepath.Join(m.Dir, "module.pb"))
	if err != nil {
		t.Fatal(err)
	}
	var set descriptorpb.FileDescriptorSet
	if err := proto.Unmarshal(body, &set); err != nil {
		t.Fatal(err)
	}
	for _, f := range set.File {
		if f.GetName() == m.File.Path() {
			if !proto.Equal(f, protodesc.ToFileDescriptorProto(m.File)) {
				t.Fatal("module.pb and the Go bindings differ; run scripts/sync.sh")
			}
			return packets
		}
	}
	t.Fatalf("%s is missing from module.pb", m.File.Path())
	return nil
}
