package daemon

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// memHosts names this computer mac-1 and reaches three hosts: one by a team alias, one by its
// canonical alias alone, one by two aliases besides it.
const memHosts = `{"device_id":"dev_9","self":"mac-1","hosts":[["dev-1","gpu-a"],["dev-3"],["dev-4","node5","node5.t"]]}`

// memStrict is a home whose daemon keeps names, where a write admits no name unless told to,
// and whose store holds memGPU already.
func memStrict(t *testing.T, names string) *mem {
	m := memHome(t)
	m.strict = true
	m.names(names)
	m.new(memDoc(memExperiment, `project: "inference"`), "record", "--new-name", memGPU, "--new-name", "inference")
	return m
}

// memHost is this computer's host name as om reads it.
func memHost() string {
	host, _ := os.Hostname()
	return strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), "."), ".local")
}

// stored is the line of key in the file id, as get prints it.
func (m *mem) stored(id, key string) string {
	m.t.Helper()
	for _, line := range strings.Split(m.ok("", "get", id), "\n") {
		if v, ok := strings.CutPrefix(line, key+": "); ok {
			return v
		}
	}
	return ""
}

func TestMemoryThisComputer(t *testing.T) {
	t.Parallel()
	unknown := "(its Open Machine name cannot be read here)"
	cannot := "this computer's Open Machine name cannot be read here (~/.local/state/openmachine-om/names.json), so work on it cannot be named yet. Connect Open Machine, or in a sandbox ask the person to allow reading that file; then run again"
	for _, c := range []struct{ names, want string }{
		{"", memHost()}, // Open Machine was never installed here
		{memHosts, "mac-1"},
		{`{"self":"mac-1.acme"}`, "mac-1.acme"},
		{"{}", unknown},
		{`{"device_id":"dev_9","self":""}`, unknown},
		{`{"self":`, unknown},
		{`{"self":"Not A Name"}`, unknown},
		{`{"self":"mac-1","pad":"` + strings.Repeat("x", 64<<10) + `"}`, unknown},
		{"folder", unknown},
	} {
		m := memHome(t)
		m.strict = true
		m.names(c.names)
		if c.names == "folder" {
			os.Remove(filepath.Join(m.home, ".local", "state", "openmachine-om", "names.json"))
		}
		if got := m.ok("", "brief"); got != "om memory: nothing kept for no project on "+c.want+".\n"+memLast {
			t.Errorf("names %.40q: brief printed %q, want this computer %s", c.names, got, c.want)
		}
		// The name is unknown for writes too: no work on this computer can be named.
		doc := memDoc(memConclusion, `gpu: "none"`, `machine: "`+memHost()+`"`)
		if c.want == unknown {
			m.refused(cannot, doc, "propose")
		} else if got := m.stored(m.new(doc, "propose", "--new-name", memHost()), "machine"); got != `"`+memHost()+`"` {
			t.Errorf("names %.40q: this computer's host name was written %s", c.names, got)
		}
	}
	// A names.json this account cannot read, which no mode makes on Windows.
	if os.Getuid() != 0 && runtime.GOOS != "windows" {
		m := memHome(t)
		memShut(t, filepath.Join(m.home, ".local", "state", "openmachine-om", "names.json"))
		if got := m.ok("", "brief"); !strings.Contains(got, " on "+unknown+".\n") {
			t.Errorf("with names.json unreadable brief printed %q", got)
		}
		m.strict = true
		m.refused(cannot, memDoc(memConclusion, `gpu: "none"`, `machine: "`+memHost()+`"`), "propose")
	}
}

func TestMemoryMachines(t *testing.T) {
	t.Parallel()
	m := memStrict(t, memHosts)
	m.new(memDoc(memExperiment, `machines: ["gpu-b"]`), "record", "--new-name", "gpu-b")
	// Spellings of one machine fold silently, and a list keeps each once.
	for in, want := range map[string]string{
		`["GPU-A.om"]`: `["gpu-a"]`, `["gpu-a.om."]`: `["gpu-a"]`, `[" gpu-a ", "GPU-A"]`: `["gpu-a"]`, `["MAC-1"]`: `["mac-1"]`,
		`["dev-3"]`: `["dev-3"]`, `["node5"]`: `["node5"]`, `["Node5.T.om"]`: `["node5.t"]`, `["GPU-B"]`: `["gpu-b"]`,
	} {
		if got := m.stored(m.new(memDoc(memExperiment, `machines: `+in), "record"), "machines"); got != want {
			t.Errorf("machines %s were written %s, want %s", in, got, want)
		}
	}
	// A note's empty list is written as it is.
	if got := m.stored(m.new(memDoc(memNote, `machines: []`), "record"), "machines"); got != `[]` {
		t.Errorf("an empty list was written %s", got)
	}
	host := memHost()
	reaches := "Open Machine reaches gpu-a, dev-3, node5.t; this store names gpu-b, node5"
	for in, want := range map[string]string{
		`["alice@gpu-a"]`:     `machine "alice@gpu-a" is not a machine's name: write "gpu-a"`,
		`["ssh -p 22 gpu-a"]`: `machine "ssh -p 22 gpu-a" is not a machine's name: write "gpu-a"`,
		`["gpu-a:2222"]`:      `machine "gpu-a:2222" is not a machine's name: write "gpu-a"`,
		`["GPU A"]`:           `machine "GPU A" is not a machine's name: write its Open Machine name without .om, or what hostname prints on it`,
		`["dev-1"]`:           `machine "dev-1" is gpu-a's canonical alias: write "gpu-a"`,
		`["dev-4"]`:           `machine "dev-4" is node5.t's canonical alias: write "node5.t"`,
		`["` + host + `"]`:    `machine "` + host + `" is this computer's hostname, and this computer is named "mac-1" here: write that. If the work ran on another machine of that hostname, run again with --new-name ` + host,
		`["gpu_a"]`:           `machine "gpu_a" is written "gpu-a" here: use that. If it is another machine, run again with --new-name gpu_a`,
		`["gpu-a.team"]`:      `machine "gpu-a.team" is written "gpu-a" here: use that. If it is another machine, run again with --new-name gpu-a.team`,
		`["node7"]`:           `machine "node7" is new here. This computer is mac-1; ` + reaches + `. If the work ran on it, named as hostname prints it there, run again with --new-name node7`,
		// Each problem of a document, in one line.
		`["node7", "gpu_a"]`: `machine "node7" is new here. This computer is mac-1; ` + reaches + `. If the work ran on it, named as hostname prints it there, run again with --new-name node7; machine "gpu_a" is written "gpu-a" here: use that. If it is another machine, run again with --new-name gpu_a`,
	} {
		m.refused(want, memDoc(memExperiment, `machines: `+in), "record")
	}
	// --new-name admits a new machine, and the store then holds it.
	m.refused(`--new-name "node8" names no machine, gpu or project of this document`, memDoc(memExperiment), "record", "--new-name", "node8")
	m.new(memDoc(memExperiment, `machines: ["Node7"]`), "record", "--new-name", "node7")
	if got := m.stored(m.new(memDoc(memExperiment, `machines: ["node7"]`), "record"), "machines"); got != `["node7"]` {
		t.Errorf("node7 was written %s", got)
	}
	// And this computer's host name, as another machine of that name, while this computer's name is known.
	m.new(memDoc(memConclusion, `gpu: "none"`, `machine: "`+host+`"`), "propose", "--new-name", host)

	// In a no-project place, and while this computer's name cannot be read.
	m.dir = m.home
	m.refused(`machine "node9" is new here. This computer is mac-1; Open Machine reaches gpu-a, dev-3, node5.t; this store names `+strings.Join(slices.Sorted(slices.Values([]string{"gpu-b", host, "node5", "node7"})), ", ")+`. If the work ran on it, named as hostname prints it there, run again with --new-name node9`,
		memDoc(memConclusion, `gpu: "none"`, `machine: "node9"`), "propose", "--global")
	m.names("{}")
	m.refused(`machine "node9" is new here. This computer's Open Machine name cannot be read here; this store names `+strings.Join(slices.Sorted(slices.Values([]string{"dev-3", "gpu-a", "gpu-b", host, "mac-1", "node5", "node5.t", "node7"})), ", ")+`. If the work ran on it, named as hostname prints it there, run again with --new-name node9`,
		memDoc(memConclusion, `gpu: "none"`, `machine: "node9"`), "propose", "--global")
}

func TestMemoryProjectNames(t *testing.T) {
	t.Parallel()
	m := memStrict(t, memHosts)
	m.new(memDoc(memNote, `project: "core"`), "record", "--new-name", "core")
	// This place's project, in any case, and one of the store's, as stored.
	for in, want := range map[string]string{`"INFERENCE"`: `"inference"`, `""`: `"inference"`, `"Core"`: `"core"`} {
		if got := m.stored(m.new(memDoc(memNote, `project: `+in), "record"), "project"); got != want {
			t.Errorf("project %s was written %s, want %s", in, got, want)
		}
	}
	// --new-name naming this place's project names a project of the document.
	m.new(memDoc(memNote, `project: "inference"`), "record", "--new-name", "inference")
	m.refused(`project "In_ference" is written "inference" here: use that. Use --new-name In_ference only if the person requested a separate project`, memDoc(memNote, `project: "In_ference"`), "record")
	m.refused(`project "c-o-r-e" is written "core" here: use that. Use --new-name c-o-r-e only if the person requested a separate project`, memDoc(memNote, `project: "c-o-r-e"`), "record")
	m.refused(`project "foo" is new here. This place is inference; this store also names core. Use no-project or an existing project. Add --new-name foo only if the person asked to create it`, memDoc(memNote, `project: "foo"`), "record")
	m.dir = m.home
	m.refused(`project "foo" is new here. This place has no project; this store also names core, inference. Use no-project or an existing project. Add --new-name foo only if the person asked to create it`, memDoc(memNote, `project: "foo"`), "record")
	if got := m.stored(m.new(memDoc(memNote, `project: "foo"`), "record", "--new-name", "foo"), "project"); got != `"foo"` {
		t.Errorf("a new project was written %s", got)
	}
}

func TestMemoryGPUs(t *testing.T) {
	t.Parallel()
	// The line a machine's tool prints, and the identity om writes.
	for line, want := range map[string]string{
		"NVIDIA GeForce RTX 3060, 12288 MiB":               "NVIDIA GeForce RTX 3060 [12GB]",
		"NVIDIA GeForce RTX 3060, 8192 MiB":                "NVIDIA GeForce RTX 3060 [8GB]",
		"NVIDIA GeForce RTX 4060 Ti, 16380 MiB":            "NVIDIA GeForce RTX 4060 Ti [16GB]",
		"NVIDIA GeForce RTX 2080 SUPER, 7982 MiB":          "NVIDIA GeForce RTX 2080 SUPER [8GB]",
		"NVIDIA GeForce RTX 2080 SUPER, 8192 MiB":          "NVIDIA GeForce RTX 2080 SUPER [8GB]",
		"  NVIDIA  GeForce RTX 5090,   32607 MiB ":         "NVIDIA GeForce RTX 5090 [32GB]",
		"NVIDIA H100 80GB HBM3, 81559 MiB":                 "NVIDIA H100 80GB HBM3 [80GB]",
		"NVIDIA H200, 143771 MiB":                          "NVIDIA H200 [141GB]",
		"NVIDIA A100-SXM4-40GB, 40537 MiB":                 "NVIDIA A100-SXM4-40GB [40GB]",
		"Tesla T4, 15360 MiB":                              "Tesla T4 [15GB]",
		"NVIDIA L40S, 46068 MiB":                           "NVIDIA L40S [45GB]",
		"NVIDIA GH200 480GB, 97871 MiB":                    "NVIDIA GH200 480GB [96GB]",
		"NVIDIA A100-SXM4-80GB MIG 1g.10gb, 9984 MiB":      "NVIDIA A100-SXM4-80GB MIG 1g.10gb [10GB]",
		"NVIDIA A100-SXM4-80GB, 81915 MiB, MIG 1g.10gb":    "NVIDIA A100-SXM4-80GB MIG 1g.10gb [10GB]",
		"NVIDIA H100 80GB HBM3, 81559 MiB, MIG 1c.3g.40gb": "NVIDIA H100 80GB HBM3 MIG 1c.3g.40gb [40GB]",
		"AMD Instinct MI300X, 196592 MB, 304 CU":           "AMD Instinct MI300X [192GB 304CU]",
		"AMD Instinct MI300X, 24576 MB, 38 CU":             "AMD Instinct MI300X [24GB 38CU]",
		"Apple M5 Max, 128 GB, 40-core GPU":                "Apple M5 Max [128GB 40-core]",
		"Apple M3 Max, 36 GB, 30-core GPU":                 "Apple M3 Max [36GB 30-core]",
		"Intel(R) Arc(TM) A770 Graphics, 16225243136 B":    "Intel(R) Arc(TM) A770 Graphics [16GB]",
	} {
		m := memStrict(t, memHosts)
		g, _ := json.Marshal(line)
		if got := m.stored(m.new(memDoc(memExperiment, `gpu: `+string(g), "gpu_count: 1"), "record", "--new-name", want), "gpu"); got != `"`+want+`"` {
			t.Errorf("%q was written %s, want %q", line, got, want)
		}
	}
	m := memStrict(t, memHosts)
	// Three GPUs of two kinds, each admitted, sorted with their counts.
	mixed := m.new(memDoc(memExperiment, `gpu: "NVIDIA GeForce RTX 4090, 24564 MiB + NVIDIA GeForce RTX 3090, 24576 MiB + NVIDIA GeForce RTX 4090, 24564 MiB"`, "gpu_count: 3"),
		"record", "--new-name", "NVIDIA GeForce RTX 3090 [24GB]", "--new-name", "NVIDIA GeForce RTX 4090 [24GB]")
	if got := m.stored(mixed, "gpu"); got != `"1x NVIDIA GeForce RTX 3090 [24GB] + 2x NVIDIA GeForce RTX 4090 [24GB]"` {
		t.Errorf("a mixed set was written %s", got)
	}
	m.new(memDoc(memExperiment, `gpu: "NVIDIA GeForce RTX 3060, 12288 MiB"`), "record", "--new-name", "NVIDIA GeForce RTX 3060 [12GB]")
	cmd := "nvidia-smi --query-gpu=name,memory.total --format=csv,noheader (AMD, a Mac: om memory guide)"
	for gpu, want := range map[string]string{
		`"RTX 3060"`:                                     `gpu "RTX 3060" names no memory size. Copy the line the machine prints for a GPU the job used, letter for letter: ` + cmd + `. This store has "NVIDIA GeForce RTX 3060 [12GB]"`,
		`"H100"`:                                         `gpu "H100" names no memory size. Copy the line the machine prints for a GPU the job used, letter for letter: ` + cmd,
		`"GeForce RTX 3060, 12053 MiB"`:                  `gpu "GeForce RTX 3060 [12GB]" is written "NVIDIA GeForce RTX 3060 [12GB]" here: use that. If it is other hardware, run again with --new-name "GeForce RTX 3060 [12GB]"`,
		`"NVIDIA GeForce RTX 3060, 8192 MiB"`:            `gpu "NVIDIA GeForce RTX 3060 [8GB]" (from "NVIDIA GeForce RTX 3060, 8192 MiB") is new here. If the job ran on it, run again with --new-name "NVIDIA GeForce RTX 3060 [8GB]"`,
		`"NVIDIA GeForce RTX 3060 [8GB]"`:                `gpu "NVIDIA GeForce RTX 3060 [8GB]" is new here, and om takes a new GPU only from the line the machine prints: ` + cmd,
		`"NVIDIA Graphics Device, 12282 MiB"`:            `gpu "NVIDIA Graphics Device, 12282 MiB" is what a driver prints for a GPU it does not know, so it names no GPU. Write the card's name from lspci on that machine, or from the person, with the memory nvidia-smi prints (NAME, 12282 MiB)`,
		`"NVIDIA GeForce RTX 4060 Ti, 16380 MiB, 165 W"`: `gpu "NVIDIA GeForce RTX 4060 Ti, 16380 MiB, 165 W" is not a line om reads: NAME, MEMORY UNIT as the tool prints them, then ", MIG PROFILE" for a slice, ", N CU" for AMD or ", N-core GPU" for a Mac`,
		`"NVIDIA GeForce RTX 3060, 512 MiB"`:             `gpu "NVIDIA GeForce RTX 3060, 512 MiB" is not a line om reads: NAME, MEMORY UNIT as the tool prints them, then ", MIG PROFILE" for a slice, ", N CU" for AMD or ", N-core GPU" for a Mac`,
		`"Intel(R) Graphics [0x56], 8192 MiB"`:           `gpu "Intel(R) Graphics [0x56], 8192 MiB" is not a line om reads: NAME, MEMORY UNIT as the tool prints them, then ", MIG PROFILE" for a slice, ", N CU" for AMD or ", N-core GPU" for a Mac`,
		`"none"`:                                         `gpu_count 0 goes with gpu "none", and gpu "none" with gpu_count 0`,
		`"NVIDIA GeForce RTX 3060 [12GB] + 2x NVIDIA GeForce RTX 5090, 32607 MiB"`: `gpu names 3 GPUs (1x NVIDIA GeForce RTX 3060 [12GB] + 2x NVIDIA GeForce RTX 5090 [32GB]) and gpu_count is 2: give one line for each GPU the job used, joined with " + "`,
	} {
		m.refused(want, memDoc(memExperiment, `gpu: `+gpu, "gpu_count: 2"), "record")
	}
	// A typed identity that is new is refused even with --new-name: its memory comes from a tool.
	m.refused(`gpu "NVIDIA GeForce RTX 3060 [8GB]" is new here, and om takes a new GPU only from the line the machine prints: `+cmd,
		memDoc(memExperiment, `gpu: "NVIDIA GeForce RTX 3060 [8GB]"`), "record", "--new-name", "NVIDIA GeForce RTX 3060 [8GB]")
	// Case and spaces change nothing; none needs no --new-name; a conclusion's 2x is not kept.
	if got := m.stored(m.new(memDoc(memConclusion, `gpu: "nvidia geforce rtx 3060  [12GB]"`), "propose"), "gpu"); got != `"NVIDIA GeForce RTX 3060 [12GB]"` {
		t.Errorf("a typed identity was written %s", got)
	}
	if got := m.stored(m.new(memDoc(memConclusion, `topic: "two"`, `gpu: "2x NVIDIA GeForce RTX 5090, 32607 MiB"`), "propose"), "gpu"); got != `"`+memGPU+`"` {
		t.Errorf("a conclusion's 2x line was written %s", got)
	}
	if got := m.stored(m.new(memDoc(memExperiment, `gpu: "NONE"`, `gpu_count: 0`), "record"), "gpu"); got != `"none"` {
		t.Errorf("NONE was written %s", got)
	}
	if got := m.stored(m.new(memDoc(memConclusion, `topic: "lower"`, `gpu: "NVIDIA GeForce RTX 5090 [32gb]"`), "propose"), "gpu"); got != `"`+memGPU+`"` {
		t.Errorf("an identity in lower case was written %s", got)
	}
	// A baseline an older om wrote with the tool line is the same hardware as its identity.
	olderBase := "EXP-20260101T000000.000000Z-0000beef"
	memPut(t, m.store, "inference", "records", olderBase, "created: \"2026-01-01T00:00:00Z\"\n"+memExperiment+"\nproject: \"inference\"\n")
	m.new(memDoc(memExperiment, `change: "Batch 32"`, `value: 0.2`, `status: "adopted"`, `baseline: "`+olderBase+`"`), "record")

	// A conclusion an older om wrote with a GPU of no size is superseded once by one that names
	// its identity, across that difference of scope alone.
	old := "K-20261201T000000.000000Z-0000abcd"
	memPut(t, m.store, "inference", "knowledge", old, "topic: \"asr-batch-size\"\nclaim: \"Batch 24 fits.\"\nbasis: \"user_stated\"\nauthor: \"codex\"\nproject: \"inference\"\ngpu: \"RTX 5090\"\nmachine: \"GPU-A\"\n")
	m.refused(`gpu "RTX 5090" names no memory size. Copy the line the machine prints for a GPU the job used, letter for letter: `+cmd+`. This store has "`+memGPU+`"`,
		memDoc(memConclusion, `gpu: "RTX 5090"`, `topic: "other"`), "propose")
	k := m.new(memDoc(memConclusion, `machine: "gpu-a"`), "propose", "--supersede", old, "--reason", "the GPU named with its memory")
	standing := map[string]string{}
	for _, line := range memLines(m.ok("", "query", "knowledge", "id="+old+","+k, "--history")) {
		standing[line[0]] = line[1]
	}
	if standing[old] != "superseded" || standing[k] != "current" {
		t.Errorf("after the supersede: %v", standing)
	}
	code, _, _ := m.run(memDoc(memConclusion, `machine: "gpu-a"`, `claim: "Batch 20 fits."`), "propose", "--supersede", old, "--reason", "again")
	if code != 1 {
		t.Errorf("a second supersede of %s: exit %d", old, code)
	}
}

// A GPU an older om kept as its tool's line is known as the identity the line makes: a write of
// the same line, or of the identity, needs no --new-name.
func TestMemoryOlderGPULine(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	m.names(memHosts)
	memPut(t, m.store, "inference", "records", "EXP-20260101T000000.000000Z-0000beef", "created: \"2026-01-01T00:00:00Z\"\n"+memExperiment+"\nproject: \"inference\"\n")
	if got := m.stored(m.new(memDoc(memExperiment), "record"), "gpu"); got != `"`+memGPU+`"` {
		t.Errorf("the older line again was written %s", got)
	}
	m = memHome(t)
	m.strict = true
	m.names(memHosts)
	memPut(t, m.store, "inference", "knowledge", "K-20260101T000000.000000Z-0000beef", "topic: \"tile-size\"\nclaim: \"Tile 64.\"\nbasis: \"user_stated\"\nproject: \"inference\"\ngpu: \"NVIDIA GeForce RTX 5090, 32607 MiB\"\n")
	if got := m.stored(m.new(memDoc(memConclusion, `gpu: "`+memGPU+`"`), "propose"), "gpu"); got != `"`+memGPU+`"` {
		t.Errorf("the identity of the older line was written %s", got)
	}
}

func TestMemoryQueryFolding(t *testing.T) {
	t.Parallel()
	m := memStrict(t, memHosts)
	// What older om versions wrote, in their spellings.
	memPut(t, m.store, "inference", "knowledge", "K-20261201T000000.000000Z-00000001", "topic: \"a\"\nclaim: \"A.\"\nbasis: \"user_stated\"\ngpu: \"RTX 5090\"\nmachine: \"GPU-A\"\n")
	memPut(t, m.store, "inference", "knowledge", "K-20261201T000000.000000Z-00000002", "topic: \"b\"\nclaim: \"B.\"\nbasis: \"user_stated\"\nmachine: \"Mac-1.local\"\n")
	memPut(t, m.store, "inference", "records", "NOTE-20261201T000000.000000Z-00000003", "kind: \"note\"\ntitle: \"Machines.\"\nmachines: [\"gpu-b\"]\n")
	gpuA := m.new(memDoc(memConclusion, `machine: "gpu-a"`), "propose")
	for query, want := range map[string][]string{
		"machine=GPU-A": {"K-20261201T000000.000000Z-00000001", gpuA},
		"machine=gpu-a": {"K-20261201T000000.000000Z-00000001", gpuA},
		"machine=mac-1": {"K-20261201T000000.000000Z-00000002"},
		// A conclusion that leaves a scope key out holds for every value of it.
		"gpu=RTX 5090":      {"K-20261201T000000.000000Z-00000001", "K-20261201T000000.000000Z-00000002"},
		"gpu=" + memGPU:     {gpuA, "K-20261201T000000.000000Z-00000002"},
		"project=":          {"K-20261201T000000.000000Z-00000001", "K-20261201T000000.000000Z-00000002"},
		"project=INFERENCE": {"K-20261201T000000.000000Z-00000001", gpuA, "K-20261201T000000.000000Z-00000002"},
	} {
		if got := memIDs(m.ok("", "query", "knowledge", query, "topic=a,b,asr-batch-size")); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("query %s found %v, want %v", query, got, want)
		}
	}
	// machines= finds a record that leaves it out.
	if got := memIDs(m.ok("", "query", "records", "machines=", "kind=note")); len(got) != 0 {
		t.Errorf("machines= found %v", got)
	}
	m.new(memDoc(memNote), "record")
	if got := memIDs(m.ok("", "query", "records", "machines=")); len(got) != 1 {
		t.Errorf("machines= found %v", got)
	}
	m.refused(`machine "gpu_a" is written "gpu-a" here: query machine=gpu-a`, "", "query", "knowledge", "machine=gpu_a")
	m.refused(`gpu "RTX 5090 [32GB]" is written "`+memGPU+`" here: query gpu='`+memGPU+`'`, "", "query", "knowledge", "gpu=RTX 5090 [32GB]")
}

func TestMemoryProvenance(t *testing.T) {
	m := memStrict(t, memHosts)
	file := func(id string) []string {
		t.Helper()
		paths, _ := filepath.Glob(filepath.Join(m.store, "*", "*", id+".md"))
		if len(paths) != 1 {
			t.Fatalf("%s is in %v", id, paths)
		}
		b, _ := os.ReadFile(paths[0])
		return strings.Split(string(b), "\n")
	}
	saved := daemon.MemoryBy
	t.Cleanup(func() { daemon.MemoryBy = saved })
	daemon.MemoryBy = func() (string, string) { return "codex", "0.3.7" }
	note := m.new(memDoc(memNote), "record")
	k := m.new(memDoc(memConclusion, `basis: "inferred"`), "propose")
	out := m.ok("", "mark", "confirm", k, "--author", "a", "--reason", "seen")
	m.new(memDoc(memNote, `project: "core"`), "record", "--new-name", "core")
	m.ok("", "group", "openmachine", "inference", "core")
	ids := []string{note, k, strings.Fields(out)[0]}
	for _, line := range memLines(m.ok("", "query", "knowledge", "topic=group")) {
		ids = append(ids, line[0])
	}
	for _, id := range ids {
		if lines := file(id); len(lines) < 5 || lines[3] != `om_tool: "codex"` || lines[4] != `om_version: "0.3.7"` {
			t.Errorf("%s begins %q", id, lines[:min(5, len(lines))])
		}
	}
	if ids := memIDs(m.ok("", "query", "records", "om_tool=codex")); len(ids) != 2 {
		t.Errorf("om_tool=codex found %v", ids)
	}
	if got := m.stored(note, "om_version"); got != `"0.3.7"` {
		t.Errorf("get printed om_version %s", got)
	}
	if line := m.ok("", "query", "records", "id="+note); strings.Contains(line, "codex") {
		t.Errorf("a query line shows provenance: %q", line)
	}
	// What is not a tool's name or a release is written unknown.
	daemon.MemoryBy = func() (string, string) { return "ghp_0123456789abcdefghijklmnopqrstuvwxyz", "0.3.7\n" }
	if lines := file(m.new(memDoc(memNote), "record")); lines[3] != `om_tool: "unknown"` || lines[4] != `om_version: "unknown"` {
		t.Errorf("provenance %q", lines[3:5])
	}
	m.refused(`om_tool is set by om; remove it`, memDoc(memNote, `om_tool: "x"`), "record")
}

func TestMemoryTool(t *testing.T) {
	t.Parallel()
	type proc struct {
		parent int
		name   string
		args   []string
	}
	tree := func(procs map[int]proc) func(int) (int, string, []string) {
		return func(pid int) (int, string, []string) { p := procs[pid]; return p.parent, p.name, p.args }
	}
	shell := map[int]proc{10: {9, "zsh", []string{"zsh"}}, 9: {1, "claude", []string{"claude"}}}
	nested := map[int]proc{10: {9, "bash", nil}, 9: {8, "codex", nil}, 8: {7, "zsh", nil}, 7: {1, "claude", nil}}
	node := map[int]proc{10: {9, "bash", nil}, 9: {1, "node", []string{"node", "/usr/lib/node_modules/@google/gemini-cli/bin/gemini"}}}
	editor := map[int]proc{10: {9, "zsh", nil}, 9: {1, "Code Helper (Plugin)", nil}}
	agyIDE := map[int]proc{10: {9, "zsh", nil}, 9: {8, "language_server", nil}, 8: {1, "Antigravity", nil}}
	agyCLI := map[int]proc{10: {9, "sh", nil}, 9: {1, "agy", nil}}
	droid := map[int]proc{10: {9, "sh", nil}, 9: {1, "droid", nil}}
	aider := map[int]proc{10: {9, "sh", nil}, 9: {1, "python3", []string{"python3", "/usr/local/bin/aider"}}}
	none := map[int]proc{}
	for _, c := range []struct {
		procs map[int]proc
		env   map[string]string
		want  string
	}{
		{shell, nil, "claude-code"},
		{nested, map[string]string{"CLAUDE_CODE_SESSION_ID": "x"}, "codex"}, // a process beats a variable
		{node, nil, "gemini-cli"},
		{editor, map[string]string{"CLAUDECODE": "1"}, "unknown"},
		{agyIDE, map[string]string{"ANTIGRAVITY_AGENT": "1"}, "antigravity"}, // the app is no tool's program
		{agyIDE, nil, "unknown"},
		{agyCLI, nil, "antigravity"},
		{droid, nil, "factory-droid"},
		{aider, nil, "aider"},
		{none, map[string]string{"CLAUDE_CODE_CHILD_SESSION": "1"}, "claude-code"},
		{none, map[string]string{"AMP_CURRENT_THREAD_ID": "t", "CLAUDE_CODE_SESSION_ID": "x"}, "amp"},
		{none, map[string]string{"QWEN_CODE": "1", "GEMINI_CLI": "1"}, "qwen-code"},
		{none, map[string]string{"CODEX_THREAD_ID": "0", "OPENCODE": "false"}, "unknown"},
		{none, map[string]string{"ZED_TERM": "true", "CURSOR_AGENT": "1"}, "cursor"},
		{none, map[string]string{"ZED_TERM": "true"}, "zed"},
		{none, map[string]string{"AI_AGENT": "claude-code_2-1-307_agent"}, "claude-code"},
		{none, map[string]string{"AI_AGENT": "github_copilot_vscode"}, "github-copilot"},
		{none, map[string]string{"AI_AGENT": "1"}, "unknown"},
		{none, nil, "unknown"},
	} {
		if got := daemon.Tool(10, func(k string) string { return c.env[k] }, tree(c.procs)); got != c.want {
			t.Errorf("%v %v: %q, want %q", c.procs, c.env, got, c.want)
		}
	}
}

// namesDaemon runs device's daemon until t ends, in a new home whose state holds names, if
// any, as an earlier daemon left it, and returns the path of its names.json once it listens.
func namesDaemon(t *testing.T, origin, device, names string) string {
	home, err := os.MkdirTemp(shortTemp, "omd-")
	if err != nil {
		t.Fatal(err)
	}
	home, _ = filepath.EvalSymlinks(home)
	t.Cleanup(func() { os.RemoveAll(home) })
	path := filepath.Join(daemon.StateDir(home), "names.json")
	os.MkdirAll(filepath.Dir(path), 0o700)
	os.WriteFile(path, []byte(names), 0o600)
	signIn(t, home, origin, device, make([]byte, ed25519.SeedSize))
	core := coreScript(t, home, "exit 1")
	ownEntry(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { runNative(ctx, core); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, 10*time.Second, "the daemon's socket", func() bool {
		_, err := os.Stat(filepath.Join(daemon.StateDir(home), socketFile))
		return err == nil
	})
	return path
}

// The daemon writes names.json at start and from each lease, and keeps it without Cloud and
// across a restart; another device's daemon, or a damaged file, starts it again.
func TestMemoryNamesDaemon(t *testing.T) {
	c, srv := codeCloud(t)
	onHardware(t, "hardware-A", nil)
	holds := func(t *testing.T, path, what, want string) {
		t.Helper()
		waitFor(t, 10*time.Second, what, func() bool { b, _ := os.ReadFile(path); return string(b) == want })
		if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 { // Windows has no modes
			t.Errorf("%s: names.json %v, %v", what, info, err)
		}
	}
	want := `{"device_id":"dev_names","self":"mac-1.acme","name":"Alice's Mac","hosts":[["dev-gpu","gpu-01.acme"],["dev-x"]]}` + "\n"
	t.Run("a lease", func(t *testing.T) {
		home := runDaemon(t, srv.URL, "dev_names", "exit 1")
		path := filepath.Join(daemon.StateDir(home), "names.json")
		holds(t, path, "names.json at start", `{"device_id":"dev_names","self":"","hosts":[]}`+"\n")
		p := c.presence()
		l := granted()
		l.Hosts = []daemon.Host{{DeviceID: "dev_gpu", Aliases: []string{"dev-gpu", "gpu-01.acme", "Not A Name"}}, {DeviceID: "dev_x", Aliases: []string{"dev-x"}}}
		lease := frame(p.renewal(), "r1", 60000, l)
		lease["devices"] = json.RawMessage(`[{"device_id":"dev_names","name":"Alice's Mac","mode":"full_access","alias":"mac-1.acme","state":"online","last_seen_at":1,"core_version":null}]`)
		p.write(lease)
		p.applied(t, "r1")
		holds(t, path, "names.json after the lease", want)
		p.conn.CloseNow()
		time.Sleep(300 * time.Millisecond)
		holds(t, path, "names.json without Cloud", want)
		// It is the file om memory reads: this computer's team alias, and the hosts' aliases.
		m := &mem{t: t, home: home, store: filepath.Join(home, ".openmachine", "memory"), self: "om", dir: filepath.Join(home, "inference"), now: time.Now, strict: true}
		m.repo(m.dir, "")
		if got := m.ok("", "brief"); !strings.HasPrefix(got, "om memory: nothing kept for no project on mac-1.acme.\n") {
			t.Errorf("brief printed %q", got)
		}
		if got := m.stored(m.new(memDoc(memConclusion, `gpu: "none"`, `machine: "GPU-01.acme.om"`), "propose"), "machine"); got != `"gpu-01.acme"` {
			t.Errorf("a host's team alias was written %s", got)
		}
	})
	for _, c := range []struct{ name, device, names, want string }{
		{"a restart", "dev_names", want, want},
		{"another device", "dev_other", want, `{"device_id":"dev_other","self":"","hosts":[]}` + "\n"},
		{"a damaged file", "dev_names", `{"device_id":"dev_names","self":`, `{"device_id":"dev_names","self":"","hosts":[]}` + "\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := namesDaemon(t, srv.URL, c.device, c.names)
			time.Sleep(300 * time.Millisecond)
			holds(t, path, "names.json after "+c.name, c.want)
		})
	}
}
