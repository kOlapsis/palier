# Issue #17: a held run keeps the images its rollback needs, and a failed rollback is reported.
# 1. whoami and a copy of it, whoamib, share the same old image and both hold on failure (palier.on_failure: hold).
# 2. Both runs end held; keeping whoamib must not delete the old image the held run of whoami still needs.
# 3. Rolling whoami back then succeeds: the image was still there.
# 4. The same failure again, the old image removed by hand this time: palier rollback must fail with its cause and a non-zero exit, and the run ends failed.
set -x
# No automatic apply in the middle of the test: the bench applies a versions-only plan on its own.
postpone_until=$(date -u -d '+30 days' +%F)
$PALIER exec -T palier palier postpone whoami "$postpone_until"
# whoamib does not exist yet: postpone it in the database before its first scan, so the bench does not apply its plan on its own.
sql "INSERT INTO decisions (stack, kind, until, author, at) VALUES ('whoamib', 'postpone', '$postpone_until', 'lab', '$(date -u +%FT%TZ)')"
cd /apps/whoami
cp compose.yaml /tmp/whoami-compose.orig
old_ref=$(docker inspect whoami-whoami-1 --format '{{.Config.Image}}')
old_id=$(docker image inspect "$old_ref" --format '{{.Id}}')
echo "old image shared by both stacks: $old_ref ($old_id)"
awk '/restart: always/ { print; print "    labels:"; print "      palier.on_failure: hold"; next } { print }' /tmp/whoami-compose.orig > compose.yaml
docker compose up -d
mkdir -p /apps/whoamib
cat > /apps/whoamib/compose.yaml <<EOF
name: whoamib

services:
  whoami:
    image: $old_ref
    restart: always
    labels:
      palier.on_failure: hold
EOF
cd /apps/whoamib
docker compose up -d
rescan whoami
rescan whoamib

break_target() {
	target=${2:-}
	[ -n "$target" ] || target=$(sql "SELECT json_extract(body, '$.steps[0].changes[0].to') FROM plans WHERE stack = '$1'")
	[ -n "$target" ] || { echo "no plan for $1"; exit 1; }
	lab_image "${old_ref%:*}:$target" "echo whoami broken; exit 1"
	echo "target $target of $1 broken"
}

apply_and_wait() {
	previous=$(sql "SELECT coalesce(max(id), 0) FROM runs")
	$PALIER exec -T palier palier apply "$1" --yes --detach >/dev/null
	for i in $(seq 1 90); do
		status=$(sql "SELECT status FROM runs WHERE id > $previous ORDER BY id DESC LIMIT 1")
		[ "$status" != running ] && [ -n "$status" ] && break
		sleep 2
	done
	run=$(sql "SELECT id FROM runs WHERE id > $previous ORDER BY id DESC LIMIT 1")
	sql "SELECT id, stack, status, substr(error, 1, 160) FROM runs WHERE id = $run"
}

echo "=== 1. both runs hold, keeping one must not delete the image the other needs ==="
break_target whoami
target_a=$target
break_target whoamib
[ "$target_a" = "$target" ] || { echo "FAIL: the two stacks do not share the same target"; exit 1; }
apply_and_wait whoami
run_a=$run
[ "$(sql "SELECT status FROM runs WHERE id = $run_a")" = held ] || { echo "FAIL: the run of whoami did not hold"; exit 1; }
apply_and_wait whoamib
run_b=$run
[ "$(sql "SELECT status FROM runs WHERE id = $run_b")" = held ] || { echo "FAIL: the run of whoamib did not hold"; exit 1; }
echo "both stacks run the broken image, no container uses $old_ref anymore"
$PALIER exec -T palier palier keep "$run_b"
[ "$(sql "SELECT status FROM runs WHERE id = $run_b")" = kept ] || { echo "FAIL: keep did not end kept"; exit 1; }
sql "SELECT message FROM run_events WHERE run_id = $run_b AND message LIKE '%still needed%'"
[ -n "$(sql "SELECT message FROM run_events WHERE run_id = $run_b AND message LIKE '%still needed%'")" ] || { echo "FAIL: the keep did not report the image it spared"; exit 1; }
docker image inspect "$old_id" >/dev/null || { echo "FAIL: keeping whoamib deleted the image the held run of whoami needs"; exit 1; }
echo "the old image is still there after the keep"

echo "=== 2. rolling whoami back succeeds ==="
$PALIER exec -T palier palier rollback "$run_a"
[ "$(sql "SELECT status FROM runs WHERE id = $run_a")" = rolled_back ] || { echo "FAIL: rollback did not end rolled_back"; exit 1; }
echo "whoami back to: $(whoami_image)"

echo "=== 3. a rollback that fails is reported, with its cause ==="
rescan whoami
break_target whoami
apply_and_wait whoami
run_c=$run
[ "$(sql "SELECT status FROM runs WHERE id = $run_c")" = held ] || { echo "FAIL: the run of whoami did not hold again"; exit 1; }
docker rmi -f "$old_ref" >/dev/null
echo "old image removed by hand: $old_ref"
if msg=$($PALIER exec -T palier palier rollback "$run_c" 2>&1); then
	echo "FAIL: the failed rollback reported success"
	exit 1
fi
echo "palier rollback said: $msg"
case $msg in
	*404*) ;;
	*) echo "FAIL: the cause of the failure is missing"; exit 1 ;;
esac
[ "$(sql "SELECT status FROM runs WHERE id = $run_c")" = failed ] || { echo "FAIL: the run did not end failed"; exit 1; }
sql "SELECT id, status, substr(error, 1, 200) FROM runs WHERE id = $run_c"

# Put whoami back as the bench started it, and drop the copy.
cd /apps/whoami
cp /tmp/whoami-compose.orig compose.yaml
docker compose up -d
docker rmi -f "${old_ref%:*}:$target" >/dev/null 2>&1 || true
cd /apps/whoamib
docker compose down >/dev/null
cd /
rm -rf /apps/whoamib
sql "DELETE FROM decisions WHERE kind = 'postpone' AND stack IN ('whoami', 'whoamib')"
rescan whoami
echo "whoami back to: $(whoami_image)"
