package ssh

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/provider"
	"github.com/Exploded-views/bitc/internal/provider/bundle"
)

// The upload transport (Task H.5): the job's commit goes to the host as a git bundle on the
// gate session, right after the boot frame of `slot-boot --run`. No deploy key, no job ref on a
// forge and no forge reachability for code are involved.

// upload reports whether this provider is configured for the upload transport.
func (p *Provider) upload() bool { return p.core.Transport.Kind == config.TransportUpload }

// makeBundle is the shared bundle builder (package bundle): the bundle of sha, bounded by max.
func makeBundle(ctx context.Context, worktree, dir, job, sha string, max config.Size) (*bundle.Bundle, error) {
	return bundle.Make(ctx, worktree, dir, job, sha, max)
}

// The host's git must carry the fix for CVE-2024-32002 (git 2.45.1, or a distribution package
// whose changelog names it), because the host checks out a repository the job's owner controls.
const gitFloor = "2.45.1"

var gitVersionRE = regexp.MustCompile(`(\d+)\.(\d+)(?:\.(\d+))?`)

// GitFloorLine judges the host's `git --version` output and the part of its package changelog
// that names the CVE (empty when the package has none): ok at git >= 2.45.1 or when the
// changelog names CVE-2024-32002, else a fail line `ssh-git`.
func GitFloorLine(version, changelog string) provider.DoctorLine {
	line := func(level, detail string) provider.DoctorLine {
		return provider.DoctorLine{Level: level, Check: "ssh-git", Detail: detail}
	}
	m := gitVersionRE.FindStringSubmatch(version)
	if m == nil {
		return line("fail", "the host did not report its git version; upload needs git "+gitFloor+" or later")
	}
	v := m[0]
	nums := [3]int{}
	for i := range nums {
		nums[i], _ = strconv.Atoi(m[i+1])
	}
	if slices.Compare(nums[:], []int{2, 45, 1}) >= 0 {
		return line("ok", "git "+v)
	}
	if strings.Contains(changelog, "CVE-2024-32002") {
		return line("ok", "git "+v+" (the package changelog names CVE-2024-32002)")
	}
	return line("fail", fmt.Sprintf("git %s is older than %s and its package changelog does not name CVE-2024-32002", v, gitFloor))
}

// uploadLines are the doctor lines of the upload transport: the transport itself, and the git
// rule judged from the two items `check-host --doctor` relays about the host's git
// (ssh-git-version: the `git --version` text; ssh-git-changelog: the changelog's CVE line, or
// nothing). Both items are consumed here; the judged line replaces them.
func (p *Provider) uploadLines(host []provider.DoctorLine) (rest, extra []provider.DoctorLine) {
	extra = append(extra, provider.DoctorLine{Level: "ok", Check: "ssh transport", Detail: "upload (max " + p.core.Transport.MaxBundle.String() + ")"})
	var version, changelog string
	seen := false
	for _, l := range host {
		switch l.Check {
		case "ssh-git-version":
			version, seen = l.Detail, true
		case "ssh-git-changelog":
			changelog, seen = l.Detail, true
		default:
			rest = append(rest, l)
		}
	}
	if seen || !hasFail(rest) { // a host that could not be asked at all has its own fail line
		extra = append(extra, GitFloorLine(version, changelog))
	}
	return rest, extra
}
