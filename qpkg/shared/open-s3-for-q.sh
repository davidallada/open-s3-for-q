#!/bin/sh
# Service script: QTS runs it as root at boot and shutdown, and App Center
# runs it for start, stop and restart; uninstall runs stop, then remove.
QPKG_NAME="open-s3-for-q"
CONF=/etc/config/qpkg.conf
S3_ADDR=":7070"
S3_HTTP_ADDR=":7074"         # plain HTTP for clients that reach the NAS by IP, which no CA certificate names
ADMIN_ADDR="127.0.0.1:7071" # loopback only: QTS's web server passes /open-s3-for-q on to it
METRICS_ADDR=":7072"         # Prometheus scrapes it over the network; it holds no secret and no name
PPROF_ADDR=""               # Go profiling on a loopback address such as 127.0.0.1:7075; empty means off
START_WAIT=60               # seconds until a start gives up; QPKG_TIMEOUT in qpkg.cfg covers it and the stop after it
PIDFILE="/var/run/$QPKG_NAME.pid"
LOCK="$PIDFILE.lock"

QPKG_ROOT=$(/sbin/getcfg "$QPKG_NAME" Install_Path -d "" -f "$CONF")
# State (the registry with every S3 key, and the root key) is beside .qpkg on
# the install volume and in no share, so it outlives an uninstall, which
# deletes the whole package directory. The recorded path can go through a
# .qpkg link on another volume, so the real one is taken.
STATE="$(dirname "$(dirname "$(readlink -f "$QPKG_ROOT")")")/.$QPKG_NAME"
BIN=$(readlink -f "$QPKG_ROOT/$QPKG_NAME")
LOG="$QPKG_ROOT/log/$QPKG_NAME.log"
CERT="$STATE/tls/cert.pem"
KEY="$STATE/tls/key.pem"
export QNAP_QPKG="$QPKG_NAME" # Resource Monitor counts our processes under the package

# event writes to the QTS event log: 0 information, 1 warning, 2 error.
event() {
    /sbin/log_tool -t"$1" -uSystem -p127.0.0.1 -mlocalhost -a "[$QPKG_NAME] $2"
    echo "$2"
}

# The PID file outlives a server that died, and as root kill -0 succeeds on any PID: the PID is
# ours only while it runs our binary (marked deleted once an upgrade has replaced the file).
running() {
    [ -f "$PIDFILE" ] || return 1
    case "$(readlink "/proc/$(cat "$PIDFILE")/exe" 2>/dev/null)" in
    "$BIN" | "$BIN (deleted)") return 0 ;;
    esac
    return 1
}

# One start, stop or restart at a time. The lock is a link to its holder's PID (ln -s is atomic),
# and one whose holder is no longer this script, which a killed run leaves, is taken over. QTS runs
# the script under two names, in init.d and in rcS.d; both hold the package's name.
lock() {
    until ln -s "$$" "$LOCK" 2>/dev/null; do
        holder=$(readlink "$LOCK") && ! grep -qF "$QPKG_NAME" "/proc/$holder/cmdline" 2>/dev/null && [ "$(readlink "$LOCK")" = "$holder" ] && rm -f "$LOCK"
        sleep 1
    done
    trap 'rm -f "$LOCK"' EXIT
}

# Seconds since boot: the clock can still jump while the NAS boots.
uptime_s() { cut -d. -f1 /proc/uptime; }

do_start() {
    [ -d "$QPKG_ROOT" ] || { event 2 "install path is missing"; return 1; }
    running && return 0

    umask 077
    mkdir -p "$STATE" "$QPKG_ROOT/log" || { event 2 "cannot create $STATE"; return 1; }
    # The root key is used only inside the service (it owns the buckets); nobody types it.
    # A file without the secret (a write cut off) is made again: the key is only ours, and every
    # start gives each bucket its owner from it again.
    if ! grep -q '^OS3Q_ROOT_SECRET_KEY=.' "$STATE/root-key.env" 2>/dev/null; then
        {
            # tr complains when head has read enough and closes the pipe
            echo "OS3Q_ROOT_ACCESS_KEY=$(tr -dc 'A-Z0-9' </dev/urandom 2>/dev/null | head -c 20)"
            echo "OS3Q_ROOT_SECRET_KEY=$(tr -dc 'A-Za-z0-9' </dev/urandom 2>/dev/null | head -c 40)"
        } >"$STATE/root-key.env.new"
        if ! { grep -q '^OS3Q_ROOT_SECRET_KEY=.' "$STATE/root-key.env.new" && mv -f "$STATE/root-key.env.new" "$STATE/root-key.env"; }; then
            rm -f "$STATE/root-key.env.new"
            event 2 "cannot make the root key in $STATE"
            return 1
        fi
    fi
    # Keep one old log. The log is only cut here, at a start.
    if [ -f "$LOG" ] && [ "$(wc -c <"$LOG")" -gt 10485760 ]; then
        mv -f "$LOG" "$LOG.1"
    fi
    # S3 is served over HTTPS on S3_ADDR (plain HTTP is on S3_HTTP_ADDR). A self-signed certificate
    # is made unless both files exist; existing files are never replaced, so the owner can supply
    # their own (both, then a restart).
    if [ ! -e "$CERT" ] || [ ! -e "$KEY" ]; then
        if [ -e "$CERT" ] || [ -e "$KEY" ]; then
            event 2 "only one of $CERT and $KEY exists; supply both, or remove both to have a new certificate made"
            return 1
        fi
        host=$(hostname)
        names="DNS:$host,DNS:localhost,IP:127.0.0.1"
        if [ -x /sbin/ifconfig ]; then
            # busybox prints "inet addr:10.0.0.1", newer net-tools "inet 10.0.0.1"
            for ip in $(/sbin/ifconfig | sed -n 's/.*inet \(addr:\)\{0,1\}\([0-9.]*\).*/\2/p' | grep -v '^127\.'); do
                names="$names,IP:$ip"
            done
        else
            event 1 "no /sbin/ifconfig: the S3 certificate names no address of the NAS but 127.0.0.1"
        fi
        mkdir -p "$(dirname "$CERT")"
        # Made under other names and renamed, so a cut-off run leaves no file that looks finished.
        if ! /usr/bin/openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 3650 \
            -subj "/CN=$host" -addext "subjectAltName=$names" -addext "basicConstraints=critical,CA:FALSE" \
            -addext "keyUsage=critical,digitalSignature" -addext "extendedKeyUsage=serverAuth" \
            -keyout "$KEY.new" -out "$CERT.new" >>"$LOG" 2>&1; then
            rm -f "$KEY.new" "$CERT.new"
            event 2 "cannot make the S3 certificate with /usr/bin/openssl; see $LOG"
            return 1
        fi
        if ! { mv -f "$KEY.new" "$KEY" && mv -f "$CERT.new" "$CERT"; }; then
            event 2 "cannot move the new S3 certificate into $(dirname "$CERT")"
            return 1
        fi
    fi

    # A server that the PID file does not name, such as one whose PID file was lost, would answer
    # below in place of ours.
    if /sbin/curl --silent --fail --max-time 1 "http://$ADMIN_ADDR/healthz" >/dev/null 2>&1; then
        event 2 "another process answers on $ADMIN_ADDR already; stop it first"
        return 1
    fi

    (
        set -a
        # shellcheck source=/dev/null
        . "$STATE/root-key.env"
        set +a
        # setsid: started from a terminal (an install over SSH), it must not die when that closes.
        exec setsid "$QPKG_ROOT/$QPKG_NAME" -state-dir "$STATE" -listen "$S3_ADDR" -listen-http "$S3_HTTP_ADDR" -tls-cert "$CERT" -tls-key "$KEY" -admin-listen "$ADMIN_ADDR" -metrics-listen "$METRICS_ADDR" -pprof-listen "$PPROF_ADDR" >>"$LOG" 2>&1
    ) &
    pid=$!
    if ! echo "$pid" >"$PIDFILE"; then
        # Without the file, no stop would find the server.
        stop_pid "$pid"
        rm -f "$PIDFILE"
        event 2 "cannot write $PIDFILE; the service was stopped again"
        return 1
    fi

    # Success only once it answers: App Center shows "running" from our exit code.
    give_up=$(($(uptime_s) + START_WAIT))
    until /sbin/curl --silent --fail --max-time 1 "http://$ADMIN_ADDR/healthz" >/dev/null 2>&1; do
        # Not running(): until the subshell has exec'd, its exe is the shell.
        if ! kill -0 "$pid" 2>/dev/null; then
            rm -f "$PIDFILE"
            event 2 "the service exited at start; see $LOG"
            return 1
        fi
        if [ "$(uptime_s)" -ge "$give_up" ]; then
            do_stop
            event 2 "the service did not answer within $START_WAIT s; see $LOG"
            return 1
        fi
        sleep 1
    done
    # /healthz answers from any process on the port, such as a server an older script left behind.
    running || { rm -f "$PIDFILE"; event 2 "another process answers on $ADMIN_ADDR; see $LOG"; return 1; }
    # Started, but a bucket may be closed (its share not mounted yet, or locked); the service retries.
    /sbin/curl --silent --fail --max-time 5 "http://$ADMIN_ADDR/readyz" >/dev/null 2>&1 ||
        event 1 "started, but not every bucket is served yet; see http://$ADMIN_ADDR/readyz on the NAS"
    return 0
}

# stop_pid ends a server of ours, and kills one that takes more than 25 s.
stop_pid() {
    kill "$1"
    i=0
    while kill -0 "$1" 2>/dev/null; do
        i=$((i + 1))
        if [ "$i" -ge 25 ]; then
            # Uploads cut off here are repaired at the next start.
            event 1 "the service did not stop within 25 s; killed"
            kill -9 "$1"
            break
        fi
        sleep 1
    done
}

do_stop() {
    running || { rm -f "$PIDFILE"; return 0; }
    stop_pid "$(cat "$PIDFILE")"
    rm -f "$PIDFILE"
}

# Only a start looks at Enable: QTS sets it to FALSE before it calls stop.
enabled() {
    [ "$(/sbin/getcfg "$QPKG_NAME" Enable -u -d FALSE -f "$CONF")" = "TRUE" ] && return 0
    echo "$QPKG_NAME is disabled."
    return 1
}

case "$1" in
start)
    enabled || exit 1
    lock
    do_start
    ;;
stop)
    lock
    do_stop
    ;;
restart)
    lock
    do_stop
    enabled || exit 1
    do_start
    ;;
remove)
    # Nothing of ours is outside the package directory except the state, which stays on purpose.
    event 0 "uninstalled. The S3 keys and settings are kept in $STATE; delete that directory to remove them."
    ;;
*)
    echo "Usage: $0 {start|stop|restart|remove}"
    exit 1
    ;;
esac
