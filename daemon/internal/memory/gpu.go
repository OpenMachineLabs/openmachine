package memory

import (
	"errors"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A GPU is written NAME [SGB], with AMD's compute units or a Mac's GPU cores in the bracket:
// the name its machine's tool prints and the memory in whole GiB, rounded up. om makes it from
// the tool's line, and keeps no list of GPUs: one is known only once the store holds it.
var (
	toolLine = regexp.MustCompile(`^([^,\[\]]+), ?([0-9]+(?:\.[0-9]+)?) ?(MiB|MB|GiB|GB|B)(?:, ?(.+))?$`)
	identity = regexp.MustCompile(`^([^,\[\]]+) \[[0-9]+GB(?: [0-9]+CU| [0-9]+-core)?\]$`)
	migName  = regexp.MustCompile(` MIG ((?:[0-9]+c\.)?[0-9]+g\.([0-9]+)gb(?:\+[a-z]+)?)$`)
	cus      = regexp.MustCompile(`^([0-9]+) CUs?$`)
	cores    = regexp.MustCompile(`^([0-9]+)(?:-core GPU|-core| cores)$`)
	counted  = regexp.MustCompile(`^([0-9]+)x (.+)$`)
	// What a driver prints for a GPU it does not know: a fixed list of fallbacks, not of GPUs.
	unknownGPU = regexp.MustCompile(`(?i)^(NVIDIA )?Graphics Device$|Device [0-9a-f]{4}$|^Intel\(R\) Graphics \[0x..\]$|^0x[0-9a-f]+$|^gfx[0-9a-f]+$`)
	spaces     = regexp.MustCompile(`\s+`)
	words      = regexp.MustCompile(`[a-z0-9]+`)
)

var errUnknownGPU, errNoLine = errors.New("a GPU the driver does not know"), errors.New("no tool line")

// gpuOf reads one GPU: an identity as written, or a tool's line made one. fromLine says which.
func gpuOf(part string) (id string, fromLine bool, err error) {
	switch m := toolLine.FindStringSubmatch(part); {
	case identity.MatchString(part):
		return part, false, nil
	case m == nil:
		return "", true, errNoLine
	case unknownGPU.MatchString(strings.TrimSpace(m[1])):
		return "", true, errUnknownGPU
	default:
		name, qualifier := strings.TrimSpace(m[1]), m[4]
		bytes, _ := strconv.ParseFloat(m[2], 64)
		bytes *= map[string]float64{"MiB": 1 << 20, "MB": 1 << 20, "GiB": 1 << 30, "GB": 1 << 30, "B": 1}[m[3]]
		size, more := int(math.Ceil(bytes/(1<<30)-1e-9)), ""
		if mig, ok := strings.CutPrefix(qualifier, "MIG "); ok && !strings.HasSuffix(name, " MIG "+mig) {
			name, qualifier = name+" MIG "+mig, ""
		} else if ok {
			qualifier = ""
		}
		if s := migName.FindStringSubmatch(name); s != nil {
			size, _ = strconv.Atoi(s[2]) // a slice has the memory its profile names
		}
		if c := cus.FindStringSubmatch(qualifier); c != nil {
			more, qualifier = " "+c[1]+"CU", ""
		} else if c := cores.FindStringSubmatch(qualifier); c != nil {
			more, qualifier = " "+c[1]+"-core", ""
		}
		if qualifier != "" || size < 1 {
			return "", true, errNoLine
		}
		return name + " [" + strconv.Itoa(size) + "GB" + more + "]", true, nil
	}
}

// A gpuPart is one GPU of a gpu value: as written, its identity, how many, and whether a tool's
// line gave it.
type gpuPart struct {
	text, id string
	n        int
	fromLine bool
}

// readGPUs reads a gpu value, its spaces collapsed: one GPU, or several joined by " + ", each
// with an optional Nx.
func readGPUs(value string) ([]gpuPart, error) {
	var parts []gpuPart
	for _, text := range strings.Split(value, " + ") {
		part := gpuPart{text: text, n: 1}
		if m := counted.FindStringSubmatch(text); m != nil {
			part.n, _ = strconv.Atoi(m[1])
			text = m[2]
		}
		var err error
		if part.id, part.fromLine, err = gpuOf(text); err != nil {
			return nil, err
		}
		parts = append(parts, part)
	}
	return parts, nil
}

// gpuValue is how GPUs counted by identity are stored: one kind alone, its count in gpu_count,
// several as each, Nx A + My B, sorted; and how many they are.
func gpuValue(count map[string]int) (value, each string, total int) {
	ids := slices.Sorted(maps.Keys(count))
	value = ids[0]
	for i, id := range ids {
		total += count[id]
		ids[i] = strconv.Itoa(count[id]) + "x " + id
	}
	if each = strings.Join(ids, " + "); len(ids) > 1 {
		value = each
	}
	return value, each, total
}

// loose is the name of a GPU value less its bracket and the vendors' words, to find a variant of
// one stored: RTX 5090 and NVIDIA GeForce RTX 5090 [32GB] are both rtx5090.
func loose(v string) string {
	name, _, _ := strings.Cut(v, " [")
	return strings.Join(slices.DeleteFunc(words.FindAllString(strings.ToLower(name), -1), func(w string) bool {
		return oneOf("nvidia|geforce|tesla|amd|apple|intel|r|tm|instinct|radeon", w)
	}), "")
}

// bracket is the part of an identity in [ ].
func bracket(id string) string {
	_, b, _ := strings.Cut(id, " [")
	return b
}

// foldGPU is a gpu value as a query compares it: its spaces collapsed, a tool's line made its
// GPU, in lower case.
func foldGPU(v string) string {
	v = spaces.ReplaceAllString(strings.TrimSpace(v), " ")
	if parts, err := readGPUs(v); err == nil {
		count := map[string]int{}
		for _, part := range parts {
			count[part.id] += part.n
		}
		v, _, _ = gpuValue(count)
	}
	return strings.ToLower(v)
}
