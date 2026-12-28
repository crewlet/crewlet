# N rounds of six at once: the case under a load like CI's
go test -race -c -o /tmp/e3861 ./internal/engine || exit 1
cd internal/engine
for r in $(seq 1 "$1"); do
  for i in 1 2 3 4 5 6; do
    ( timeout 170 /tmp/e3861 -test.run 'TestANodeReadsARestoredLogFromTheFirstRecordSince$/written_past' >/tmp/o.$r.$i 2>&1; echo "$r.$i $?" >>/tmp/codes ) &
  done; wait
done
cut -d' ' -f2 /tmp/codes | sort | uniq -c
for f in $(grep -v ' 0$' /tmp/codes | cut -d' ' -f1 | head -4); do
  echo "== $f"; grep -E 'node-c|restoredstart|no_snapshot|refus|offer|donor' /tmp/o.$f | grep -vE 'llm_sign_in|store_opened' | cut -c1-900 | head -40
done
