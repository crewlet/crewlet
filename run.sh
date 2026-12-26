# The whole package's race build beside five copies of the one case, for nine minutes.
cp rig/zz_lost_internal_test.go.txt tree/internal/queue/jetstream/zz_lost_internal_test.go
(cd tree && git apply ../rig/a.patch && python3 ../rig/count.py) || exit 1
cd tree && go test -race -c -o /tmp/j.test ./internal/queue/jetstream || exit 1
cd internal/queue/jetstream; mkdir -p /tmp/o; end=$((SECONDS+540))
[ -n "$ZZ_SLOW" ] || (i=0; while [ $SECONDS -lt $end ]; do i=$((i+1)); timeout 600 /tmp/j.test -test.skip '^TestZZLost$' -test.timeout 590s > /tmp/whole-$i 2>&1; done) &
for n in $([ -n "$ZZ_SLOW" ] && echo 1 2 || echo 1 2 3 4 5); do
  (i=0; while [ $SECONDS -lt $end ]; do i=$((i+1)); timeout 300 /tmp/j.test -test.run '^TestZZLost$' -test.v > /tmp/o/$n-$i 2>&1; done) &
done
wait
# only what happened before the external half was over counts: the shutdown cuts every connection
for f in /tmp/o/*; do sed '/EXTERNAL over/q' "$f" > "$f.x"; done
bad=$(grep -l 'EXTERNAL over failed=true' /tmp/o/*.x); cut=$(grep -l 'CLIENT disconnected' /tmp/o/*.x)
n() { echo "$1" | grep -c .; }
echo "retry='$ZZ_RETRY' runs $(ls /tmp/o/*.x | wc -l) over $(grep -l 'EXTERNAL over' /tmp/o/*.x | wc -l) failed $(n "$bad") cut $(n "$cut") failed-and-cut $(n "$(echo "$bad" | xargs -r grep -l 'CLIENT disconnected')")"
grep -h '^ *--- FAIL\|copyread_test.go' /tmp/whole-* | head -n 10; ls /tmp/whole-* | wc -l
grep -h 'NOTICE' /tmp/o/*.x | sed 's/^ZZ [0-9]* *[0-9.]* //; s/cid:[0-9]*/cid/; s/127.0.0.1:[0-9]*/addr/; s/with .*//' | sort | uniq -c | sort -rn | head -n 12
echo "what each run asked across the link: runs, then kind=times"
for f in /tmp/o/*.x; do for k in last record-read position letter-read letter question 'answered true' 'answered false'; do echo -n "$k=$(grep -c "ZZASK external $k\\( [0-9]\\|\$\\)" "$f") "; done; grep -o 'over failed=.*' "$f"; done | sort | uniq -c | sort -rn | head -n 40
echo "asked before the cut, by kind, in the runs that were cut (external half's log only)"
for f in $cut; do sed '/CLIENT disconnected/q' "$f" | grep -o 'ZZASK external [a-z]*' | sort | uniq -c | tr '\n' ' '; echo " $f last-asks-after: $(sed '1,/CLIENT disconnected/d' "$f" | grep -o 'ZZASK external [a-z]*' | cut -d' ' -f3 | tr '\n' ' ') $(grep -o 'over failed=.*' "$f")"; done
for f in $(echo "$bad" | head -n 4) $(echo "$cut" | head -n 3); do
  echo "=== $f"; grep '^ZZ\|ZZASK\|_test.go:\|--- ' "$f" | grep -v 'JetStream connection closed' | cut -c1-300 | tail -n 170
done
