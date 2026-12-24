#!/bin/sh
# Manual, finite audit of committed source. Do not scan local credentials,
# compile exported samples, install tools or send code to a hosted scanner.
set -eu
umask 077
export GOWORK=off GOMAXPROCS=2
for tool in git tar go staticcheck govulncheck gosec gitleaks jq; do
  if ! command -v "$tool" >/dev/null; then
    echo "Missing audit tool: $tool" >&2
    exit 1
  fi
done

cd "$(git rev-parse --show-toplevel)"
rev=$(git rev-parse HEAD)
echo "Checking committed snapshot $rev. Uncommitted files are outside this scan."
audit_dir=$(mktemp -d "${TMPDIR:-/tmp}/kea-audit.XXXXXXXX")
trap 'rm -rf -- "${audit_dir:?}"' EXIT
trap 'exit 1' INT TERM HUP
mkdir "$audit_dir/src"
git archive -o "$audit_dir/src.tar" "$rev"
tar -xf "$audit_dir/src.tar" -C "$audit_dir/src"
gitleaks git --redact --no-banner --no-color --log-opts=--all .
cd "$audit_dir/src"
gitleaks dir --redact --no-banner --no-color .
go version
go mod verify
go vet -p 2 ./...
staticcheck ./...
govulncheck -version
# The repository root has no Go package. Module mode expects no patterns.
(cd cmd/kea && govulncheck -scan=module)
govulncheck -mode=source -test ./...
go build -p 2 -trimpath -o "$audit_dir/kea" ./cmd/kea
govulncheck -mode=binary "$audit_dir/kea"

# Collect every rule, including any future nosec annotations. Print only
# the locations and IDs. High findings and incomplete scans fail the target.
# Other severities still need human review, as documented in SECURITY.md.
report="$audit_dir/findings.json"
gosec -quiet -concurrency=2 -nosec=true -no-fail -fmt=json -out="$report" ./...
jq -r --arg prefix "$PWD/" --arg physical "$(pwd -P)/" '
  .Stats, (.Issues[]? | [.severity,.rule_id,(.file|ltrimstr($prefix)|ltrimstr($physical)),.line] | @tsv)
' "$report"
jq -e '(.GolangErrors|length) == 0 and .Stats.files > 0 and
  .Stats.found == (.Issues|length) and all(.Issues[]?; .severity == "MEDIUM" or .severity == "LOW")' "$report" >/dev/null
echo "Automated checks complete. Review all reported locations before release."
