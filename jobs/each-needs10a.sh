set -u
RED=0; date +%T
for c in $(git rev-list --reverse a88f79426e037baf8bed084dfeb59cd53a3c549a..HEAD); do
  git checkout -q --force "$c"; echo "== $(git log -1 --format=%s | cut -c1-90)"
  if git diff --quiet "$c^" "$c" -- '*.go'; then echo "build 0, vet 0: no Go in it"; continue; fi
  go build ./... > /tmp/each.log 2>&1; B=$?
  go vet ./internal/... ./cmd/... >> /tmp/each.log 2>&1; V=$?
  echo "build $B, vet $V, unformatted: $(git show --name-only --diff-filter=d --format= "$c" | grep '\.go$' | xargs -r gofmt -l | tr '\n' ' ')"
  [ $B = 0 ] && [ $V = 0 ] || { RED=1; grep -v '^#' /tmp/each.log | sed -n '1,40p'; }
  date +%T
done
exit $RED
