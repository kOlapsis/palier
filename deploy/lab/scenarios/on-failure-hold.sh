# palier.on_failure: hold — a failed step holds the run for a decision instead of rolling back.
# 1. whoami gets the label and a data directory, and a broken target image makes the step fail.
# 2. The run must end held: the stack stays on the broken image, the volume copy stays, apply is refused, an incident opens.
# 3. palier rollback <run> puts the stack back at its last verified step and drops the copy.
# 4. The same failure again, then palier keep <run> ends it kept and drops the copy; the stack stays as the failed step left it.
# 5. Without the label, the same failure rolls back at once: the default is unchanged.
set -x
# No automatic apply in the middle of the test: the bench applies a versions-only plan on its own.
$PALIER exec -T palier palier postpone whoami 2026-12-31
cd /apps/whoami
cp compose.yaml /tmp/whoami-compose.orig
mkdir -p data && echo old > data/old.txt && echo edit > data/edited.txt
# The label and a bind mount, so that the run has a volume copy to keep; the image line is preserved.
awk '/restart: always/ { print; print "    labels:"; print "      palier.on_failure: hold"; print "    volumes:"; print "      - ./data:/data"; next } { print }' /tmp/whoami-compose.orig > compose.yaml
docker compose up -d
rescan whoami

break_target() {
	target=$(sql "SELECT json_extract(body, '$.steps[0].changes[0].to') FROM plans WHERE stack = 'whoami'")
	[ -n "$target" ] || { echo "no plan for whoami"; exit 1; }
	lab_image "docker.io/traefik/whoami:$target" "echo whoami broken; exit 1"
	echo "target $target broken"
}

apply_and_wait() {
	previous=$(sql "SELECT coalesce(max(id), 0) FROM runs")
	$PALIER exec -T palier palier apply whoami --yes --detach >/dev/null
	for i in $(seq 1 90); do
		status=$(sql "SELECT status FROM runs WHERE id > $previous ORDER BY id DESC LIMIT 1")
		[ "$status" != running ] && [ -n "$status" ] && break
		sleep 2
	done
	run=$(sql "SELECT id FROM runs WHERE id > $previous ORDER BY id DESC LIMIT 1")
	sql "SELECT id, status, substr(error, 1, 160) FROM runs WHERE id = $run"
}

copies() { docker volume ls --filter "label=palier.run=$1" --format '{{.Name}}' | tr '\n' ' '; }

echo "=== 1. hold, then rollback ==="
break_target
apply_and_wait
[ "$(sql "SELECT status FROM runs WHERE id = $run")" = held ] || { echo "FAIL: the run did not hold"; exit 1; }
echo "stack stays on the failed step: $(whoami_image)"
echo "volume copies kept: $(copies $run)"
[ -n "$(copies $run)" ] || { echo "FAIL: no volume copy kept"; exit 1; }
echo "new file during the hold:" && echo new > data/new.txt
before=$(sql "SELECT count(*) FROM runs")
msg=$($PALIER exec -T palier palier apply whoami --yes --detach 2>&1 || true)
after=$(sql "SELECT count(*) FROM runs")
echo "apply while held says: $msg"
[ "$before" = "$after" ] || { echo "FAIL: an apply started a run while held"; exit 1; }
echo "no run started while held: yes"
rescan whoami
sql "SELECT key, level, title FROM incidents WHERE key = 'whoami:held'"
$PALIER exec -T palier palier rollback "$run"
sql "SELECT id, status FROM runs WHERE id = $run"
[ "$(sql "SELECT status FROM runs WHERE id = $run")" = rolled_back ] || { echo "FAIL: rollback did not end rolled_back"; exit 1; }
echo "after rollback: $(whoami_image)"
echo "copies after rollback: $(copies $run) (want none)"
echo "data after rollback: $(ls data | tr '\n' ' ') (new.txt must be gone, old.txt back)"

echo "=== 2. hold again, then keep ==="
rescan whoami
break_target
apply_and_wait
[ "$(sql "SELECT status FROM runs WHERE id = $run")" = held ] || { echo "FAIL: the run did not hold again"; exit 1; }
$PALIER exec -T palier palier keep "$run"
sql "SELECT id, status FROM runs WHERE id = $run"
[ "$(sql "SELECT status FROM runs WHERE id = $run")" = kept ] || { echo "FAIL: keep did not end kept"; exit 1; }
echo "after keep, the stack stays as the failed step left it: $(whoami_image)"
echo "copies after keep: $(copies $run) (want none)"

echo "=== 3. without the label, the default rollback is unchanged ==="
cp /tmp/whoami-compose.orig compose.yaml
docker compose up -d
docker rmi -f "docker.io/traefik/whoami:$target" >/dev/null 2>&1 || true
rescan whoami
break_target
apply_and_wait
[ "$(sql "SELECT status FROM runs WHERE id = $run")" = rolled_back ] || { echo "FAIL: without the label the run did not roll back"; exit 1; }
echo "after the default rollback: $(whoami_image)"

# Put whoami back as the bench started it.
cp /tmp/whoami-compose.orig compose.yaml
rm -rf data
docker compose up -d
docker rmi -f "docker.io/traefik/whoami:$target" >/dev/null 2>&1 || true
# postponed() keeps the latest date: drop the decisions instead of postponing to the past.
sql "DELETE FROM decisions WHERE kind = 'postpone' AND stack = 'whoami'"
rescan whoami
echo "whoami back to: $(whoami_image)"
