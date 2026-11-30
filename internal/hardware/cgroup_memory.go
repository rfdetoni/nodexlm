package hardware

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

var mountPathEscapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

func constrainedLinuxMemory(total, available uint64) (uint64, uint64) {
	membership, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return total, available
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return total, available
	}
	return applyCgroupMemory(total, available, string(membership), string(mounts))
}

func applyCgroupMemory(total, available uint64, membership, mounts string) (uint64, uint64) {
	var v1, v2 string
	for line := range strings.SplitSeq(membership, "\n") {
		fields := strings.SplitN(line, ":", 3)
		if len(fields) != 3 || !filepath.IsAbs(fields[2]) {
			continue
		}
		if fields[0] == "0" && fields[1] == "" {
			v2 = fields[2]
		} else if strings.Contains(","+fields[1]+",", ",memory,") {
			v1 = fields[2]
		}
	}
	for line := range strings.SplitSeq(mounts, "\n") {
		before, after, ok := strings.Cut(line, " - ")
		mount, fs := strings.Fields(before), strings.Fields(after)
		if !ok || len(mount) < 5 || len(fs) < 3 {
			continue
		}
		var group, limitFile, usageFile string
		switch {
		case fs[0] == "cgroup2":
			group, limitFile, usageFile = v2, "memory.max", "memory.current"
		case fs[0] == "cgroup" && strings.Contains(","+fs[2]+",", ",memory,"):
			group, limitFile, usageFile = v1, "memory.limit_in_bytes", "memory.usage_in_bytes"
		}
		if group == "" {
			continue
		}
		root := mountPathEscapes.Replace(mount[3])
		dir := filepath.Clean(mountPathEscapes.Replace(mount[4]))
		if !filepath.IsAbs(root) || !filepath.IsAbs(dir) {
			continue
		}
		rel, err := filepath.Rel(root, group)
		if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
			// A cgroup namespace can report membership relative to its root
			// while mountinfo still names that root's path in the hierarchy.
			rel = strings.TrimPrefix(filepath.Clean(group), "/")
		}
		for current := filepath.Join(dir, rel); ; current = filepath.Dir(current) {
			limit, ok := readCgroupUint(filepath.Join(current, limitFile))
			if ok && limit < 1<<60 {
				total = min(total, limit)
				available = min(available, limit)
				if used, ok := readCgroupUint(filepath.Join(current, usageFile)); ok {
					available = min(available, limit-min(used, limit))
				}
			}
			if current == dir {
				break
			}
		}
	}
	return total, available
}

func readCgroupUint(path string) (uint64, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	value, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	return value, err == nil
}
