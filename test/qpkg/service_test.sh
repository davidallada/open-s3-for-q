#!/bin/sh
# Runs the package's service script against the real binary, off the NAS, with
# stand-ins for the QTS tools it calls. Usage: service_test.sh <path to open-s3-for-q binary>
# Needs curl, openssl and python3.
set -eu
bin=$(realpath "$1")
here=$(dirname "$(realpath "$0")")
box=$(mktemp -d)
trap 'sh "$box/svc.sh" stop >/dev/null 2>&1; rm -rf "$box"' EXIT

# As on the NAS: the install path QTS records goes through a link on another volume.
real="$box/vol/.qpkg/open-s3-for-q"
mkdir -p "$real" "$box/other-vol" "$box/sbin" "$box/run"
ln -s "$box/vol/.qpkg" "$box/other-vol/.qpkg"
root="$box/other-vol/.qpkg/open-s3-for-q"
cp "$bin" "$root/open-s3-for-q"
echo TRUE >"$box/enable"
# getcfg <section> <field> ...: only the two fields the script reads.
cat >"$box/sbin/getcfg" <<STUB
#!/bin/sh
case "\$2" in Install_Path) echo "$root" ;; Enable) cat "$box/enable" ;; esac
STUB
printf '#!/bin/sh\necho "$@" >>"%s/events"\n' "$box" >"$box/sbin/log_tool"
printf '#!/bin/sh\nexec curl "$@"\n' >"$box/sbin/curl"
printf '#!/bin/sh\nexec openssl "$@"\n' >"$box/sbin/openssl"
# Both formats the script must read: busybox's ("inet addr:") and newer net-tools' ("inet ").
cat >"$box/sbin/ifconfig" <<'STUB'
#!/bin/sh
cat <<'OUT'
eth0      Link encap:Ethernet  HWaddr 24:5E:BE:00:00:01
          inet addr:192.0.2.10  Bcast:192.0.2.255  Mask:255.255.255.0
eth1: flags=4163<UP,BROADCAST,RUNNING,MULTICAST>  mtu 1500
        inet 198.51.100.7  netmask 255.255.255.0  broadcast 198.51.100.255
lo        Link encap:Local Loopback
          inet addr:127.0.0.1  Mask:255.0.0.0
OUT
STUB
chmod +x "$box/sbin/"*
# Four free ports, so that two runs on one machine do not meet. They are below the kernel's ephemeral
# range, as in internal/testport: no outgoing connection can take one between two starts.
ports=$(python3 -c '
import random, socket
low = int(open("/proc/sys/net/ipv4/ip_local_port_range").read().split()[0])
held = []
while len(held) < 4:
    s = socket.socket()
    try:
        s.bind(("127.0.0.1", random.randrange(max(low - 10000, 1024), low)))
        held.append(s)
    except OSError:
        s.close()
print(*(s.getsockname()[1] for s in held))')
read -r s3_port s3_http_port admin_port metrics_port <<PORTS
$ports
PORTS
sed -e "s|/sbin/|$box/sbin/|g" -e "s|/usr/bin/openssl|$box/sbin/openssl|" \
    -e "s|/var/run/|$box/run/|" -e "s|/etc/config/qpkg.conf|$box/qpkg.conf|" \
    -e "s|^S3_ADDR=.*|S3_ADDR=\"127.0.0.1:$s3_port\"|" -e "s|^S3_HTTP_ADDR=.*|S3_HTTP_ADDR=\"127.0.0.1:$s3_http_port\"|" \
    -e "s|^ADMIN_ADDR=.*|ADMIN_ADDR=\"127.0.0.1:$admin_port\"|" -e "s|^METRICS_ADDR=.*|METRICS_ADDR=\"127.0.0.1:$metrics_port\"|" \
    "$here/../../qpkg/shared/open-s3-for-q.sh" >"$box/svc.sh"
svc() { sh "$box/svc.sh" "$@"; }
state="$box/vol/.open-s3-for-q"
pidfile="$box/run/open-s3-for-q.pid"
fail() { echo "FAIL: $1"; [ -f "$root/log/open-s3-for-q.log" ] && tail -5 "$root/log/open-s3-for-q.log"; exit 1; }

svc start || fail "start returned $?"
kill -0 "$(cat "$pidfile")" || fail "no process after start"
# A start from a terminal (an install over SSH) must not tie the service to that terminal's session.
[ "$(ps -o sid= -p "$(cat "$pidfile")" | tr -d ' ')" != "$(ps -o sid= -p $$ | tr -d ' ')" ] ||
    fail "the service runs in the session of whoever started it, and dies with it"
[ -d "$state" ] || fail "the state directory is not beside the real .qpkg directory"
[ ! -e "$box/other-vol/.open-s3-for-q" ] || fail "the state directory was made on the volume that only holds the link"
curl -sf "http://127.0.0.1:$admin_port/readyz" >/dev/null || fail "/readyz does not answer after start returned"
curl -sf "http://127.0.0.1:$metrics_port/metrics" | grep -q "^go_goroutines " || fail "/metrics does not answer after start returned"
[ "$(stat -c %a "$state")" = 700 ] || fail "state directory mode is $(stat -c %a "$state"), want 700"
[ "$(stat -c %a "$state/root-key.env")" = 600 ] || fail "root key file mode is not 600"

# S3 is on HTTPS with the certificate the start made, and on plain HTTP on its own port.
cert="$state/tls/cert.pem" tlskey="$state/tls/key.pem"
[ -s "$cert" ] || fail "no certificate in $state/tls after start"
[ -s "$tlskey" ] || fail "no TLS key in $state/tls after start"
[ "$(stat -c %a "$tlskey")" = 600 ] || fail "TLS key mode is $(stat -c %a "$tlskey"), want 600"
s3_code() { curl -s -o /dev/null -w '%{http_code}' --max-time 2 "$@"; }
# 403: the server's answer to a request without a key.
[ "$(s3_code --cacert "$cert" "https://localhost:$s3_port/")" = 403 ] || fail "S3 over HTTPS with the made certificate did not answer 403"
# versitygw answers plain HTTP on a TLS listener with a 400 that says to use https.
curl -s --max-time 2 "http://127.0.0.1:$s3_port/" | grep -q 'retry with https://' || fail "S3 does not turn plain HTTP away"
# Plain HTTP has its own port.
[ "$(s3_code "http://127.0.0.1:$s3_http_port/")" = 403 ] || fail "S3 over plain HTTP on its own port did not answer 403"
san=$(openssl x509 -noout -ext subjectAltName -in "$cert")
for want in "DNS:$(hostname)" DNS:localhost "IP Address:127.0.0.1" "IP Address:192.0.2.10" "IP Address:198.51.100.7"; do
    case "$san" in *"$want"*) ;; *) fail "the certificate's names lack $want: $san" ;; esac
done
fingerprint() { openssl x509 -noout -fingerprint -sha256 -in "$cert"; }
fp=$(fingerprint)

key=$(cksum <"$state/root-key.env")
pid=$(cat "$pidfile")
svc start || fail "a second start returned $?"
[ "$(cat "$pidfile")" = "$pid" ] || fail "a second start replaced the running process"

svc restart || fail "restart returned $?"
[ "$(cat "$pidfile")" != "$pid" ] || fail "restart kept the old process"
kill -0 "$pid" 2>/dev/null && fail "the old process is alive after restart"
[ "$(cksum <"$state/root-key.env")" = "$key" ] || fail "restart made a new root key"
[ "$(fingerprint)" = "$fp" ] || fail "restart made a new certificate"

svc stop || fail "stop returned $?"
[ ! -f "$pidfile" ] || fail "the PID file is left after stop"
curl -sf --max-time 1 "http://127.0.0.1:$admin_port/healthz" >/dev/null 2>&1 && fail "it still answers after stop"
svc stop || fail "a second stop returned $?"

# The server died without a stop and its PID went to another process: that one is not the service.
sleep 300 &
other=$!
echo "$other" >"$pidfile"
svc start || fail "start with a stale PID file returned $?"
curl -sf --max-time 1 "http://127.0.0.1:$admin_port/healthz" >/dev/null || fail "start with a stale PID file started nothing"
svc stop || fail "stop returned $?"
kill -0 "$other" 2>/dev/null || fail "start or stop killed the process a stale PID file named"

# An upgrade replaces the binary under the running server; stop must still stop it.
svc start || fail "start returned $?"
cp "$root/open-s3-for-q" "$box/new-binary" && mv -f "$box/new-binary" "$root/open-s3-for-q"
svc stop || fail "stop after the binary was replaced returned $?"
curl -sf --max-time 1 "http://127.0.0.1:$admin_port/healthz" >/dev/null 2>&1 && fail "it still answers after a stop, once its binary was replaced"

# Two starts at once (a second click, or a boot start beside a manual one) leave one server, and one
# stop stops it. Without a lock, which PID the file keeps is chance, so this is tried a few times.
for try in 1 2 3 4 5; do
    svc start >"$box/start1" 2>&1 &
    s1=$!
    svc start >"$box/start2" 2>&1 &
    s2=$!
    wait $s1 || fail "the first of two starts at once returned $? (try $try): $(cat "$box/start1")"
    wait $s2 || fail "the second of two starts at once returned $? (try $try): $(cat "$box/start2")"
    [ "$(readlink "/proc/$(cat "$pidfile")/exe")" = "$(readlink -f "$root/open-s3-for-q")" ] ||
        fail "after two starts at once, the PID file does not name the running server (try $try)"
    svc stop || fail "stop returned $?"
    curl -sf --max-time 1 "http://127.0.0.1:$admin_port/healthz" >/dev/null 2>&1 && fail "it still answers after two starts at once and a stop (try $try)"
done

# A lock that a killed run left (its PID now another process's) does not block a start.
ln -s "$other" "$pidfile.lock"
timeout 30 sh "$box/svc.sh" start || fail "start with a lock a killed run left returned $?"
svc stop || fail "stop returned $?"
[ ! -e "$pidfile.lock" ] || fail "the lock is left after stop"
kill "$other"

# QTS runs the script under two names. A run under one waits for a run under the other: here a stop
# comes while a start still waits for its first answer, which curl holds back.
mkdir "$box/init.d" "$box/rcS.d"
cp "$box/svc.sh" "$box/init.d/open-s3-for-q.sh"
cp "$box/svc.sh" "$box/rcS.d/QS101open-s3-for-q"
printf '#!/bin/sh\n[ -e "%s/hold" ] && : >"%s/held" && while [ -e "%s/hold" ]; do sleep 0.1; done\nexec curl "$@"\n' "$box" "$box" "$box" >"$box/sbin/curl"
: >"$box/hold"
sh "$box/rcS.d/QS101open-s3-for-q" start >"$box/start1" 2>&1 &
s1=$!
n=0
until [ -e "$box/held" ]; do
    n=$((n + 1))
    [ $n -le 100 ] || fail "the start did not get to its first check in 10 s"
    sleep 0.1
done
sh "$box/init.d/open-s3-for-q.sh" stop >/dev/null 2>&1 &
s2=$!
sleep 2.5 # the stop tries the lock once a second
[ "$(readlink "$pidfile.lock")" = "$s1" ] || fail "a stop under the script's other name took the lock of a start that runs"
rm "$box/hold"
wait $s1 || fail "a start with a stop waiting for it returned $?: $(cat "$box/start1")"
wait $s2 || fail "the stop that waited returned $?"
[ ! -f "$pidfile" ] || fail "the stop that waited stopped nothing"
printf '#!/bin/sh\nexec curl "$@"\n' >"$box/sbin/curl"

# A server that the PID file does not name still answers: a start fails, and does not report that
# server as its own.
svc start || fail "start returned $?"
lost=$(cat "$pidfile")
rm "$pidfile"
: >"$box/events"
for try in 1 2 3; do
    svc start >/dev/null && fail "start returned success while a server it did not start answers (try $try)"
done
grep -q "another process answers" "$box/events" || fail "a start beside a left-over server left no event"
[ ! -f "$pidfile" ] || fail "a start beside a left-over server left a PID file"
kill -0 "$lost" 2>/dev/null || fail "a start beside a left-over server stopped it"
echo "$lost" >"$pidfile"
svc stop || fail "stop returned $?"

# A start that cannot write the PID file leaves no server behind, which no stop would find.
mkdir "$pidfile"
: >"$box/events"
svc start >/dev/null 2>&1 && fail "start returned success without a PID file"
grep -q "cannot write $pidfile" "$box/events" || fail "a start without a PID file left no event"
curl -sf --max-time 1 "http://127.0.0.1:$admin_port/healthz" >/dev/null 2>&1 && fail "a start that could not write the PID file left its server running"
rmdir "$pidfile"

# A server that takes connections and never answers makes each check last a second. A start gives up
# by the clock all the same (13 s here; counting the checks it would be 22 s), and stops the server.
printf '#!/bin/sh\nsleep 1\nexit 28\n' >"$box/sbin/curl"
sed 's/^START_WAIT=[0-9]*/START_WAIT=10/' "$box/svc.sh" >"$box/short.sh"
began=$(date +%s)
sh "$box/short.sh" start >/dev/null && fail "start returned success although the service never answered"
took=$(($(date +%s) - began))
[ "$took" -le 17 ] || fail "a start that waits 10 s for an answer took $took s"
[ ! -f "$pidfile" ] || fail "a start without an answer left a PID file"
curl -sf --max-time 1 "http://127.0.0.1:$admin_port/healthz" >/dev/null 2>&1 && fail "a start without an answer left its server running"
printf '#!/bin/sh\nexec curl "$@"\n' >"$box/sbin/curl"

# A root key file cut off after its first line is made again, and the start works.
head -n 1 "$state/root-key.env" >"$box/half-key" && cp "$box/half-key" "$state/root-key.env"
svc start || fail "start with a cut-off root key file returned $?"
grep -q '^OS3Q_ROOT_SECRET_KEY=.' "$state/root-key.env" || fail "the cut-off root key file was not made again"
[ "$(stat -c %a "$state/root-key.env")" = 600 ] || fail "the root key file made again has mode $(stat -c %a "$state/root-key.env"), want 600"
[ ! -e "$state/root-key.env.new" ] || fail "making the root key left root-key.env.new"
svc stop || fail "stop returned $?"

echo FALSE >"$box/enable"
svc start >/dev/null && fail "start ran a disabled package"
[ ! -f "$pidfile" ] || fail "a disabled package was started"
echo TRUE >"$box/enable"

# A start that cannot work must fail, and say so in the event log.
python3 -c 'import socket,sys,time; s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(("127.0.0.1",int(sys.argv[2]))); s.listen(); open(sys.argv[1], "w").close(); time.sleep(30)' "$box/squatting" "$admin_port" &
squatter=$!
n=0
until [ -f "$box/squatting" ]; do
    n=$((n + 1))
    [ $n -le 100 ] || fail "the squatter did not take the admin port in 10 s"
    sleep 0.1
done
: >"$box/events"
if svc start >/dev/null; then kill $squatter; fail "start returned success although the admin port was taken"; fi
kill $squatter
grep -q "exited at start" "$box/events" || fail "a failed start left no event"
[ ! -f "$pidfile" ] || fail "a failed start left a PID file"

# A certificate the owner supplies (both files replaced) is served and kept.
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=supplied \
    -addext subjectAltName=DNS:localhost -keyout "$tlskey" -out "$cert" 2>/dev/null
fp=$(fingerprint)
mine=$(cat "$cert" "$tlskey" | cksum)
svc start || fail "start with a supplied certificate returned $?"
[ "$(cat "$cert" "$tlskey" | cksum)" = "$mine" ] || fail "start replaced a supplied certificate"
[ "$(s3_code --cacert "$cert" "https://localhost:$s3_port/")" = 403 ] || fail "S3 does not serve the supplied certificate"
[ "$(fingerprint)" = "$fp" ] || fail "the supplied certificate changed"
svc stop || fail "stop returned $?"

# Half a pair is not guessed at.
rm "$tlskey"
: >"$box/events"
svc start >/dev/null && fail "start returned success with a certificate and no key"
grep -q "$cert.*$tlskey" "$box/events" || fail "the event for half a pair does not name both files"
[ ! -f "$pidfile" ] || fail "a start with half a pair left a PID file"
[ ! -e "$tlskey" ] || fail "start made a key beside a lone certificate"
[ "$(fingerprint)" = "$fp" ] || fail "start replaced a lone certificate"

# No openssl: no start (no fallback to plain HTTP), no half-made files.
rm -rf "$state/tls"
printf '#!/bin/sh\nexit 1\n' >"$box/sbin/openssl"
: >"$box/events"
svc start >/dev/null && fail "start returned success although the certificate could not be made"
grep -q "certificate" "$box/events" || fail "a failed certificate left no event"
[ ! -f "$pidfile" ] || fail "a failed certificate left a PID file"
[ -z "$(ls -A "$state/tls" 2>/dev/null)" ] || fail "a failed certificate left files: $(ls -A "$state/tls")"

# As an upgrade from a version without TLS: the state is there, tls/ is not.
printf '#!/bin/sh\nexec openssl "$@"\n' >"$box/sbin/openssl"
svc start || fail "start on state without tls/ returned $?"
[ "$(s3_code --cacert "$cert" "https://localhost:$s3_port/")" = 403 ] || fail "S3 is not on HTTPS after a start on state without tls/"
svc stop || fail "stop returned $?"

svc remove >/dev/null || fail "remove returned $?"
[ -s "$state/root-key.env" ] || fail "remove deleted the state"
echo "PASS: service script"
