# The whole package's race build beside five copies of the one case, for nine minutes.
cp rig/zz_lost_internal_test.go.txt tree/internal/queue/jetstream/zz_lost_internal_test.go
cd tree && go test -race -c -o /tmp/j.test ./internal/queue/jetstream || exit 1
cd internal/queue/jetstream; mkdir -p /tmp/o; end=$((SECONDS+540))
(i=0; while [ $SECONDS -lt $end ]; do i=$((i+1)); timeout 600 /tmp/j.test -test.skip '^TestZZLost$' -test.timeout 590s > /tmp/whole-$i 2>&1; done) &
for n in 1 2 3 4 5; do
  (i=0; while [ $SECONDS -lt $end ]; do i=$((i+1)); timeout 200 /tmp/j.test -test.run '^TestZZLost$' -test.v > /tmp/o/$n-$i 2>&1; done) &
done
wait
echo "runs $(ls /tmp/o | wc -l) failed $(grep -l '^--- FAIL' /tmp/o/* | wc -l) cut $(grep -l 'CLIENT disconnected' /tmp/o/* | wc -l) failed-and-cut $(grep -l '^--- FAIL' /tmp/o/* | xargs -r grep -l 'CLIENT disconnected' | wc -l)"
grep -h '^ *--- FAIL\|copyread_test.go' /tmp/whole-* | head -n 10
grep -h '^ZZ.*NOTICE' /tmp/o/* | sed 's/^ZZ [0-9]* *[0-9.]* //; s/cid:[0-9]*/cid/; s/127.0.0.1:[0-9]*/addr/; s/with .*//' | sort | uniq -c | sort -rn | head -n 12
for f in $(grep -l '^--- FAIL' /tmp/o/* | head -n 5) $(grep -l 'CLIENT disconnected' /tmp/o/* | head -n 2); do
  echo "=== $f"; grep '^ZZ\|_test.go:\|^---' "$f" | cut -c1-330 | tail -n 150
done
