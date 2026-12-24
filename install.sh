#!/bin/sh
# Tersewire Drop-In Self-Hosted Installer
#
# Zero outside services at runtime. Builds one self-contained binary with the
# embedded web UI, in-process cache, and private isolated PostgreSQL cluster
# stored inside $DATA_DIR (default: /var/lib/tersewire).
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/theesfeld/tersewire/main/install.sh | sudo sh
#   sudo ./install.sh [--port 8080] [--domain wire.example.com] [--auto-tls] \
#                     [--data-dir /var/lib/tersewire] [--no-systemd] [--uninstall]

set -eu

TERSEWIRE_REPO="${TERSEWIRE_REPO:-https://github.com/theesfeld/tersewire.git}"
TERSEWIRE_BRANCH="${TERSEWIRE_BRANCH:-main}"
GO_REQUIRED_MINOR=26
GO_DOWNLOAD_VERSION="${GO_DOWNLOAD_VERSION:-1.26.0}"
NODE_REQUIRED_MAJOR=20
NODE_DOWNLOAD_VERSION="${NODE_DOWNLOAD_VERSION:-22.14.0}"

PORT="8080"
DOMAIN=""
AUTO_TLS="0"
DATA_DIR=""
DATA_DIR_EXPLICIT="0"
NO_SYSTEMD="0"
UNINSTALL="0"

BIN_PATH="/usr/local/bin/tersewire"
SERVICE_FILE="/etc/systemd/system/tersewire.service"
ENV_DIR="/etc/tersewire"
ENV_FILE="/etc/tersewire/tersewire.env"
SERVICE_USER="tersewire"
SERVICE_GROUP="tersewire"

OS=""
ARCH=""
PKG_MGR=""
APT_UPDATED="0"
BUILD_TMP=""

log() {
	printf '[tersewire] %s\n' "$*"
}

warn() {
	printf '[tersewire] WARNING: %s\n' "$*" >&2
}

die() {
	printf '[tersewire] ERROR: %s\n' "$*" >&2
	exit 1
}

cleanup() {
	if [ -n "$BUILD_TMP" ] && [ -d "$BUILD_TMP" ]; then
		rm -rf "$BUILD_TMP"
	fi
}

trap cleanup EXIT INT TERM

usage() {
	cat <<'EOF'
Tersewire Self-Hosted Installer

Usage:
  install.sh [options]

Options:
  --port <PORT>          HTTP listen port (default: 8080)
  --domain <DOMAIN>      Bare domain or subdomain (e.g. tersewire.com or wire.example.com)
  --auto-tls             Enable built-in automatic HTTPS via ACME (requires --domain)
  --data-dir <DIR>       Data directory for private Postgres, media, and certs
                         (default: /var/lib/tersewire)
  --no-systemd           Build and install binary + data dir without systemd setup
  --uninstall            Stop/remove service & binary while preserving DATA_DIR
  -h, --help             Show this help message

Examples:
  curl -fsSL https://raw.githubusercontent.com/theesfeld/tersewire/main/install.sh | sudo sh
  sudo ./install.sh --port 8080
  sudo ./install.sh --domain wire.example.com --auto-tls
  sudo ./install.sh --uninstall
EOF
}

parse_args() {
	while [ $# -gt 0 ]; do
		case "$1" in
			--port)
				[ $# -ge 2 ] || die "--port requires a value"
				PORT="$2"
				shift 2
				;;
			--port=*)
				PORT="${1#*=}"
				shift
				;;
			--domain)
				[ $# -ge 2 ] || die "--domain requires a value"
				DOMAIN="$2"
				shift 2
				;;
			--domain=*)
				DOMAIN="${1#*=}"
				shift
				;;
			--auto-tls)
				AUTO_TLS="1"
				shift
				;;
			--data-dir)
				[ $# -ge 2 ] || die "--data-dir requires a value"
				DATA_DIR="$2"
				DATA_DIR_EXPLICIT="1"
				shift 2
				;;
			--data-dir=*)
				DATA_DIR="${1#*=}"
				DATA_DIR_EXPLICIT="1"
				shift
				;;
			--no-systemd)
				NO_SYSTEMD="1"
				shift
				;;
			--uninstall)
				UNINSTALL="1"
				shift
				;;
			-h|--help)
				usage
				exit 0
				;;
			*)
				die "Unknown option: $1 (run with --help for usage)"
				;;
		esac
	done

	# Validate PORT (1..65535)
	case "$PORT" in
		''|*[!0-9]*)
			die "Invalid --port '$PORT': must be a number between 1 and 65535"
			;;
	esac
	if [ "$PORT" -lt 1 ] || [ "$PORT" -gt 65535 ]; then
		die "Invalid --port '$PORT': must be between 1 and 65535"
	fi

	# Normalize and validate DOMAIN if provided
	if [ -n "$DOMAIN" ]; then
		DOMAIN="${DOMAIN#http://}"
		DOMAIN="${DOMAIN#https://}"
		DOMAIN="${DOMAIN%/}"
		case "$DOMAIN" in
			*/*|*' '*|*'	'*|'')
				die "Invalid --domain '$DOMAIN': provide a bare domain or subdomain (e.g. wire.example.com)"
				;;
		esac
	fi

	if [ "$AUTO_TLS" -eq 1 ] && [ -z "$DOMAIN" ]; then
		die "--auto-tls requires --domain <domain> (e.g. --domain wire.example.com --auto-tls)"
	fi

	# Default DATA_DIR
	if [ "$DATA_DIR_EXPLICIT" -eq 0 ]; then
		if [ "$(id -u)" -eq 0 ] || [ "$NO_SYSTEMD" -eq 0 ]; then
			DATA_DIR="/var/lib/tersewire"
		else
			DATA_DIR="${HOME}/.local/share/tersewire"
		fi
	fi

	# Strip trailing slash unless root
	if [ "$DATA_DIR" != "/" ]; then
		DATA_DIR="${DATA_DIR%/}"
	fi
	[ -n "$DATA_DIR" ] || die "Invalid --data-dir"
}

detect_platform() {
	raw_os="$(uname -s)"
	case "$raw_os" in
		Linux)  OS="linux" ;;
		Darwin) OS="darwin" ;;
		*)      die "Unsupported operating system: $raw_os" ;;
	esac

	raw_arch="$(uname -m)"
	case "$raw_arch" in
		x86_64|amd64)  ARCH="amd64" ;;
		aarch64|arm64) ARCH="arm64" ;;
		*)             die "Unsupported CPU architecture: $raw_arch" ;;
	esac

	if command -v apt-get >/dev/null 2>&1; then
		PKG_MGR="apt-get"
	elif command -v dnf >/dev/null 2>&1; then
		PKG_MGR="dnf"
	elif command -v yum >/dev/null 2>&1; then
		PKG_MGR="yum"
	elif command -v pacman >/dev/null 2>&1; then
		PKG_MGR="pacman"
	elif command -v brew >/dev/null 2>&1; then
		PKG_MGR="brew"
	else
		PKG_MGR=""
	fi

	log "Detected platform: ${OS}/${ARCH} (package manager: ${PKG_MGR:-none})"
}

has_systemd() {
	[ "$OS" = "linux" ] && command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]
}

pkg_install() {
	case "$PKG_MGR" in
		apt-get)
			if [ "$APT_UPDATED" -eq 0 ]; then
				log "Updating apt package index..."
				DEBIAN_FRONTEND=noninteractive apt-get update -qq
				APT_UPDATED="1"
			fi
			DEBIAN_FRONTEND=noninteractive apt-get install -y -qq "$@"
			;;
		dnf)
			dnf install -y -q "$@"
			;;
		yum)
			yum install -y -q "$@"
			;;
		pacman)
			pacman -Sy --noconfirm --needed "$@"
			;;
		brew)
			brew install "$@"
			;;
		*)
			die "No supported package manager found (apt-get, dnf, yum, pacman, brew) to install: $*"
			;;
	esac
}

ensure_base_tools() {
	missing=""
	for tool in curl git tar gzip; do
		if ! command -v "$tool" >/dev/null 2>&1; then
			missing="$missing $tool"
		fi
	done

	if [ "$OS" = "linux" ] && [ "$PKG_MGR" = "apt-get" ] && [ ! -d /etc/ssl/certs ]; then
		missing="$missing ca-certificates"
	fi

	if [ -n "$missing" ]; then
		log "Installing base tools:${missing}"
		# shellcheck disable=SC2086
		pkg_install $missing
	fi
}

find_pg_bin_dir() {
	if command -v initdb >/dev/null 2>&1 && command -v pg_ctl >/dev/null 2>&1 && command -v postgres >/dev/null 2>&1; then
		dirname "$(command -v postgres)"
		return 0
	fi

	# Search standard PostgreSQL binary directories (newest version first)
	for pattern in \
		/usr/lib/postgresql/*/bin \
		/usr/pgsql-*/bin \
		/usr/local/pgsql/bin \
		/opt/homebrew/opt/postgresql*/bin \
		/usr/local/opt/postgresql*/bin; do
		# shellcheck disable=SC2086
		matched="$(ls -d $pattern 2>/dev/null || true)"
		[ -n "$matched" ] || continue
		candidates="$(printf '%s\n' "$matched" | sort -Vr 2>/dev/null || printf '%s\n' "$matched" | sort -r)"
		for dir in $candidates; do
			if [ -x "$dir/initdb" ] && [ -x "$dir/pg_ctl" ] && [ -x "$dir/postgres" ]; then
				printf '%s\n' "$dir"
				return 0
			fi
		done
	done

	return 1
}

system_postgres_service_exists() {
	if ! has_systemd; then
		return 1
	fi
	if systemctl list-unit-files 'postgresql*.service' 2>/dev/null | grep -q 'postgresql'; then
		return 0
	fi
	return 1
}

disable_newly_installed_system_postgres() {
	if ! has_systemd; then
		return 0
	fi

	log "Disabling newly installed system PostgreSQL service (Tersewire uses its own isolated cluster in ${DATA_DIR}/postgres)..."
	for unit in postgresql postgresql.service; do
		if systemctl list-unit-files "$unit" 2>/dev/null | grep -q 'postgresql'; then
			systemctl stop "$unit" >/dev/null 2>&1 || true
			systemctl disable "$unit" >/dev/null 2>&1 || true
			systemctl mask "$unit" >/dev/null 2>&1 || true
		fi
	done

	# On Debian/Ubuntu, also stop any default cluster created by postgresql-common
	if command -v pg_ctlcluster >/dev/null 2>&1 && command -v pg_lsclusters >/dev/null 2>&1; then
		pg_lsclusters -h 2>/dev/null | while read -r ver name _rest; do
			[ -n "$ver" ] && [ -n "$name" ] || continue
			pg_ctlcluster "$ver" "$name" stop >/dev/null 2>&1 || true
		done
	fi
}

ensure_postgres_binaries() {
	if pg_dir="$(find_pg_bin_dir)"; then
		log "Found existing PostgreSQL binaries in ${pg_dir} (leaving any existing system PostgreSQL untouched)"
		return 0
	fi

	preexisting_sys_pg="0"
	if system_postgres_service_exists; then
		preexisting_sys_pg="1"
	fi

	log "PostgreSQL binaries (initdb, pg_ctl, postgres) not found; installing..."
	case "$PKG_MGR" in
		apt-get)
			pkg_install postgresql
			;;
		dnf|yum)
			pkg_install postgresql-server postgresql
			;;
		pacman)
			pkg_install postgresql
			;;
		brew)
			pkg_install postgresql@16
			;;
		*)
			die "Cannot install PostgreSQL binaries automatically (unsupported package manager). Install postgresql and re-run."
			;;
	esac

	if [ "$preexisting_sys_pg" -eq 0 ]; then
		disable_newly_installed_system_postgres
	fi

	if pg_dir="$(find_pg_bin_dir)"; then
		log "PostgreSQL binaries ready in ${pg_dir}"
	else
		die "PostgreSQL installation completed, but initdb/pg_ctl/postgres binaries were not found."
	fi
}

go_version_ok() {
	if ! command -v go >/dev/null 2>&1; then
		return 1
	fi
	ver="$(go version 2>/dev/null | awk '{print $3}' | sed 's/^go//')"
	major="$(printf '%s' "$ver" | cut -d. -f1)"
	minor="$(printf '%s' "$ver" | cut -d. -f2)"
	case "$major" in ''|*[!0-9]*) return 1 ;; esac
	case "$minor" in ''|*[!0-9]*) return 1 ;; esac
	if [ "$major" -gt 1 ] || { [ "$major" -eq 1 ] && [ "$minor" -ge "$GO_REQUIRED_MINOR" ]; }; then
		return 0
	fi
	return 1
}

ensure_go() {
	if [ -d /usr/local/go/bin ]; then
		PATH="/usr/local/go/bin:${PATH}"
		export PATH
	fi

	if go_version_ok; then
		log "Found $(go version)"
		return 0
	fi

	log "Installing Go ${GO_DOWNLOAD_VERSION}..."
	if [ "$OS" = "darwin" ] && [ "$PKG_MGR" = "brew" ]; then
		pkg_install go
		go_version_ok || die "Go 1.${GO_REQUIRED_MINOR}+ is required after brew install"
		return 0
	fi

	go_tgz="${BUILD_TMP}/go.tar.gz"
	go_url="https://go.dev/dl/go${GO_DOWNLOAD_VERSION}.${OS}-${ARCH}.tar.gz"
	curl -fsSL "$go_url" -o "$go_tgz"

	if [ "$(id -u)" -eq 0 ]; then
		rm -rf /usr/local/go
		tar -C /usr/local -xzf "$go_tgz"
		PATH="/usr/local/go/bin:${PATH}"
	else
		mkdir -p "${BUILD_TMP}/toolchain"
		tar -C "${BUILD_TMP}/toolchain" -xzf "$go_tgz"
		PATH="${BUILD_TMP}/toolchain/go/bin:${PATH}"
	fi
	export PATH

	go_version_ok || die "Failed to install Go 1.${GO_REQUIRED_MINOR}+"
	log "Installed $(go version)"
}

node_version_ok() {
	if ! command -v node >/dev/null 2>&1; then
		return 1
	fi
	major="$(node -v 2>/dev/null | sed 's/^v//' | cut -d. -f1)"
	case "$major" in ''|*[!0-9]*) return 1 ;; esac
	[ "$major" -ge "$NODE_REQUIRED_MAJOR" ]
}

ensure_node_and_pnpm() {
	if [ -d /usr/local/lib/nodejs/bin ]; then
		PATH="/usr/local/lib/nodejs/bin:${PATH}"
		export PATH
	fi

	if ! node_version_ok; then
		log "Installing Node.js v${NODE_DOWNLOAD_VERSION}..."
		if [ "$OS" = "darwin" ] && [ "$PKG_MGR" = "brew" ]; then
			pkg_install node@22
			for p in /opt/homebrew/opt/node@22/bin /usr/local/opt/node@22/bin; do
				if [ -d "$p" ]; then
					PATH="${p}:${PATH}"
					export PATH
				fi
			done
		else
			case "$ARCH" in
				amd64) node_arch="x64" ;;
				arm64) node_arch="arm64" ;;
				*)     die "Unsupported Node.js architecture: $ARCH" ;;
			esac
			node_tgz="${BUILD_TMP}/node.tar.gz"
			node_url="https://nodejs.org/dist/v${NODE_DOWNLOAD_VERSION}/node-v${NODE_DOWNLOAD_VERSION}-${OS}-${node_arch}.tar.gz"
			curl -fsSL "$node_url" -o "$node_tgz"

			if [ "$(id -u)" -eq 0 ]; then
				rm -rf /usr/local/lib/nodejs
				mkdir -p /usr/local/lib/nodejs
				tar -C /usr/local/lib/nodejs --strip-components=1 -xzf "$node_tgz"
				PATH="/usr/local/lib/nodejs/bin:${PATH}"
			else
				mkdir -p "${BUILD_TMP}/nodejs"
				tar -C "${BUILD_TMP}/nodejs" --strip-components=1 -xzf "$node_tgz"
				PATH="${BUILD_TMP}/nodejs/bin:${PATH}"
			fi
			export PATH
		fi
	fi

	node_version_ok || die "Node.js ${NODE_REQUIRED_MAJOR}+ is required"
	log "Found Node.js $(node -v)"

	if ! command -v pnpm >/dev/null 2>&1; then
		log "Enabling pnpm..."
		if command -v corepack >/dev/null 2>&1; then
			corepack enable >/dev/null 2>&1 || true
			corepack prepare pnpm@latest --activate >/dev/null 2>&1 || true
		fi
		if ! command -v pnpm >/dev/null 2>&1; then
			npm install -g pnpm >/dev/null 2>&1
		fi
	fi

	command -v pnpm >/dev/null 2>&1 || die "Failed to install pnpm"
	log "Found pnpm $(pnpm -v)"
}

is_tersewire_repo() {
	dir="$1"
	[ -f "${dir}/go.mod" ] &&
		[ -f "${dir}/cmd/tersewire/main.go" ] &&
		[ -f "${dir}/web/package.json" ] &&
		grep -q 'module github.com/theesfeld/tersewire' "${dir}/go.mod" 2>/dev/null
}

resolve_source_dir() {
	if is_tersewire_repo "$PWD"; then
		printf '%s\n' "$PWD"
		return 0
	fi

	# If invoked as a script file from another working directory, check script directory
	case "$0" in
		*/*)
			script_dir="$(CDPATH='' cd -- "$(dirname -- "$0")" 2>/dev/null && pwd || true)"
			if [ -n "$script_dir" ] && is_tersewire_repo "$script_dir"; then
				printf '%s\n' "$script_dir"
				return 0
			fi
			;;
	esac

	clone_dir="${BUILD_TMP}/src"
	log "Cloning Tersewire (${TERSEWIRE_BRANCH}) from ${TERSEWIRE_REPO}..." >&2
	git clone --depth 1 --branch "$TERSEWIRE_BRANCH" "$TERSEWIRE_REPO" "$clone_dir" >&2
	printf '%s\n' "$clone_dir"
}

build_and_install_binary() {
	src_dir="$1"

	log "Building React SPA bundle..."
	(
		cd "${src_dir}/web"
		if [ -f pnpm-lock.yaml ]; then
			pnpm install --frozen-lockfile || pnpm install
		else
			pnpm install
		fi
		pnpm run build
	)

	log "Building single self-contained Tersewire binary (-tags embedweb)..."
	tmp_bin="${BUILD_TMP}/tersewire"
	(
		cd "$src_dir"
		CGO_ENABLED=0 go build -tags embedweb -trimpath -ldflags="-s -w" -o "$tmp_bin" ./cmd/tersewire
	)

	bin_dir="$(dirname "$BIN_PATH")"
	mkdir -p "$bin_dir"
	install -m 0755 "$tmp_bin" "$BIN_PATH"
	log "Installed binary to ${BIN_PATH}"
}

ensure_user_and_data_dir() {
	if [ "$OS" = "linux" ] && [ "$(id -u)" -eq 0 ]; then
		if ! id "$SERVICE_USER" >/dev/null 2>&1; then
			nologin_shell="/usr/sbin/nologin"
			[ -x "$nologin_shell" ] || nologin_shell="/sbin/nologin"
			[ -x "$nologin_shell" ] || nologin_shell="/bin/false"

			log "Creating dedicated system user '${SERVICE_USER}'..."
			if command -v useradd >/dev/null 2>&1; then
				useradd --system --user-group --home-dir "$DATA_DIR" --no-create-home \
					--shell "$nologin_shell" --comment "Tersewire server" "$SERVICE_USER"
			elif command -v adduser >/dev/null 2>&1; then
				adduser --system --group --home "$DATA_DIR" --no-create-home \
					--shell "$nologin_shell" "$SERVICE_USER"
			else
				die "Neither useradd nor adduser found; cannot create system user '${SERVICE_USER}'"
			fi
		fi

		mkdir -p "$DATA_DIR" "${DATA_DIR}/postgres" "${DATA_DIR}/media" "${DATA_DIR}/certs"
		chown -R "${SERVICE_USER}:${SERVICE_GROUP}" "$DATA_DIR"
		chmod 0750 "$DATA_DIR" "${DATA_DIR}/media"
		chmod 0700 "${DATA_DIR}/postgres" "${DATA_DIR}/certs"
	else
		mkdir -p "$DATA_DIR" "${DATA_DIR}/postgres" "${DATA_DIR}/media" "${DATA_DIR}/certs"
		chmod 0700 "${DATA_DIR}/postgres" "${DATA_DIR}/certs"
	fi

	log "Prepared data directories in ${DATA_DIR}/{postgres,media,certs}"
}

install_systemd_service() {
	mkdir -p "$ENV_DIR"

	public_url=""
	cookie_secure="false"
	auto_tls_str="false"
	if [ "$AUTO_TLS" -eq 1 ]; then
		auto_tls_str="true"
		cookie_secure="true"
		public_url="https://${DOMAIN}"
	fi

	cat >"$ENV_FILE" <<EOF
# Managed by Tersewire install.sh (safe to customize; restart with: systemctl restart tersewire)
PORT=${PORT}
DATA_DIR=${DATA_DIR}
MEDIA_DIR=${DATA_DIR}/media
PUBLIC_DOMAIN=${DOMAIN}
PUBLIC_URL=${public_url}
AUTO_TLS=${auto_tls_str}
COOKIE_SECURE=${cookie_secure}
EOF
	chown "root:${SERVICE_GROUP}" "$ENV_FILE"
	chmod 0640 "$ENV_FILE"

	cap_lines=""
	if [ "$AUTO_TLS" -eq 1 ] || [ "$PORT" -lt 1024 ]; then
		cap_lines="AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE"
	fi

	cat >"$SERVICE_FILE" <<EOF
[Unit]
Description=Tersewire Self-Hosted Microblogging Server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${SERVICE_USER}
Group=${SERVICE_GROUP}
WorkingDirectory=${DATA_DIR}
EnvironmentFile=${ENV_FILE}
ExecStart=${BIN_PATH}
Restart=always
RestartSec=3
TimeoutStopSec=25
LimitNOFILE=65536

# Security hardening
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
ReadWritePaths=${DATA_DIR}
${cap_lines}

[Install]
WantedBy=multi-user.target
EOF
	chmod 0644 "$SERVICE_FILE"

	log "Reloading systemd and starting tersewire.service..."
	systemctl daemon-reload
	systemctl enable tersewire.service >/dev/null 2>&1
	systemctl restart tersewire.service
}

wait_for_health() {
	if [ "$AUTO_TLS" -eq 1 ] && [ -n "$DOMAIN" ]; then
		log "Waiting up to 20s for Tersewire HTTPS health check on https://${DOMAIN} (127.0.0.1:443)..."
	else
		log "Waiting up to 20s for Tersewire health check on 127.0.0.1:${PORT}..."
	fi
	attempt=0
	acme_http_ready=0
	while [ "$attempt" -lt 20 ]; do
		if [ "$AUTO_TLS" -eq 1 ] && [ -n "$DOMAIN" ]; then
			if curl -fsSk --max-time 5 --resolve "${DOMAIN}:443:127.0.0.1" "https://${DOMAIN}/api/v1/health" >/dev/null 2>&1; then
				return 0
			fi
			# If :443 fails only because ACME certificate issuance is pending (e.g. non-public
			# host or DNS not yet propagated), accept :80 listening/responding after a few tries.
			http_code="$(curl -sS --max-time 2 -o /dev/null -w '%{http_code}' -H "Host: ${DOMAIN}" "http://127.0.0.1:80/api/v1/health" 2>/dev/null || true)"
			case "$http_code" in
				200|301|302|307|308)
					acme_http_ready=1
					if [ "$attempt" -ge 3 ]; then
						warn "HTTPS (:443) certificate issuance for ${DOMAIN} is still pending, but Tersewire is listening and responding on :80 (HTTP ${http_code})."
						warn "Ensure DNS for ${DOMAIN} points to this host and ports 80/443 are reachable for automatic TLS."
						return 0
					fi
					;;
			esac
		else
			if curl -fsS --max-time 2 "http://127.0.0.1:${PORT}/api/v1/health" >/dev/null 2>&1; then
				return 0
			fi
		fi
		attempt=$((attempt + 1))
		sleep 1
	done

	if [ "$AUTO_TLS" -eq 1 ] && [ -n "$DOMAIN" ] && [ "$acme_http_ready" -eq 1 ]; then
		warn "HTTPS (:443) certificate issuance for ${DOMAIN} is still pending, but Tersewire is listening on :80."
		return 0
	fi

	warn "Tersewire did not become healthy within 20 seconds."
	if has_systemd; then
		warn "Recent service logs:"
		journalctl -u tersewire.service -n 40 --no-pager >&2 || true
	fi
	if [ "$AUTO_TLS" -eq 1 ] && [ -n "$DOMAIN" ]; then
		die "Health check failed at https://${DOMAIN}/api/v1/health (127.0.0.1:443)"
	fi
	die "Health check failed at http://127.0.0.1:${PORT}/api/v1/health"
}

detect_host() {
	if [ -n "$DOMAIN" ]; then
		printf '%s\n' "$DOMAIN"
		return 0
	fi

	host_ip=""
	if command -v ip >/dev/null 2>&1; then
		host_ip="$(ip -o -4 addr show scope global 2>/dev/null | awk '{print $4}' | cut -d/ -f1 | head -n 1 || true)"
	fi
	if [ -z "$host_ip" ] && command -v hostname >/dev/null 2>&1; then
		host_ip="$(hostname -I 2>/dev/null | awk '{print $1}' || true)"
	fi
	if [ -z "$host_ip" ] && command -v hostname >/dev/null 2>&1; then
		host_ip="$(hostname 2>/dev/null || true)"
	fi
	if [ -z "$host_ip" ]; then
		host_ip="localhost"
	fi
	printf '%s\n' "$host_ip"
}

print_success_banner() {
	detected_host="$(detect_host)"
	if [ "$AUTO_TLS" -eq 1 ] && [ -n "$DOMAIN" ]; then
		base_url="https://${DOMAIN}"
	elif [ "$PORT" -eq 80 ]; then
		base_url="http://${detected_host}"
	else
		base_url="http://${detected_host}:${PORT}"
	fi

	setup_token=""
	token_file="${DATA_DIR}/setup-token"
	if [ -r "$token_file" ]; then
		setup_token="$(tr -d ' \t\r\n' < "$token_file" 2>/dev/null || true)"
	fi

	printf '\n'
	printf '======================================================================\n'
	printf '  Tersewire is running!\n'
	printf '======================================================================\n'
	if [ -n "$setup_token" ]; then
		printf '  Open:       %s/setup?token=%s\n' "$base_url" "$setup_token"
	else
		printf '  Open:       %s\n' "$base_url"
	fi
	printf '  Data dir:   %s (private PostgreSQL, media, certs)\n' "$DATA_DIR"
	printf '  Binary:     %s\n' "$BIN_PATH"
	printf '  Config:     %s\n' "$ENV_FILE"
	printf '  Status:     systemctl status tersewire\n'
	printf '  Logs:       journalctl -u tersewire -f\n'
	printf '\n'
	printf '  Attach a bare domain (tersewire.com) or subdomain (wire.example.com):\n'
	printf '    - Built-in HTTPS: sudo ./install.sh --domain wire.example.com --auto-tls\n'
	printf '    - Caddy / Nginx:  see deploy/Caddyfile.example or deploy/nginx.conf.example\n'
	printf '======================================================================\n'
	printf '\n'
}

print_no_systemd_banner() {
	printf '\n'
	printf '======================================================================\n'
	printf '  Tersewire installed (systemd skipped)\n'
	printf '======================================================================\n'
	printf '  Binary:     %s\n' "$BIN_PATH"
	printf '  Data dir:   %s\n' "$DATA_DIR"
	printf '\n'
	printf '  Start Tersewire:\n'
	printf '    PORT=%s DATA_DIR=%s MEDIA_DIR=%s/media %s\n' "$PORT" "$DATA_DIR" "$DATA_DIR" "$BIN_PATH"
	printf '======================================================================\n'
	printf '\n'
}

do_uninstall() {
	if [ "$DATA_DIR_EXPLICIT" -eq 0 ] && [ -r "$ENV_FILE" ]; then
		saved_dir="$(sed -n 's/^DATA_DIR=//p' "$ENV_FILE" | head -n 1 || true)"
		if [ -n "$saved_dir" ]; then
			DATA_DIR="$saved_dir"
		fi
	fi

	if [ "$OS" = "linux" ] && [ "$(id -u)" -ne 0 ]; then
		if [ -e "$SERVICE_FILE" ] || { [ -e "$BIN_PATH" ] && [ ! -w "$BIN_PATH" ]; }; then
			die "--uninstall requires root privileges (re-run with sudo)"
		fi
	fi

	if has_systemd; then
		if systemctl list-unit-files tersewire.service 2>/dev/null | grep -q 'tersewire.service'; then
			log "Stopping and disabling tersewire.service..."
			systemctl stop tersewire.service >/dev/null 2>&1 || true
			systemctl disable tersewire.service >/dev/null 2>&1 || true
		fi
	fi

	if [ -f "$SERVICE_FILE" ]; then
		rm -f "$SERVICE_FILE"
		log "Removed ${SERVICE_FILE}"
	fi

	if [ -f "$ENV_FILE" ]; then
		rm -f "$ENV_FILE"
		rmdir "$ENV_DIR" 2>/dev/null || true
		log "Removed ${ENV_FILE}"
	fi

	if has_systemd; then
		systemctl daemon-reload >/dev/null 2>&1 || true
	fi

	if [ -f "$BIN_PATH" ] && [ -w "$(dirname "$BIN_PATH")" ]; then
		rm -f "$BIN_PATH"
		log "Removed ${BIN_PATH}"
	elif [ "$(id -u)" -ne 0 ] && [ -f "${HOME}/.local/bin/tersewire" ]; then
		rm -f "${HOME}/.local/bin/tersewire"
		log "Removed ${HOME}/.local/bin/tersewire"
	fi

	printf '\n'
	printf '======================================================================\n'
	printf '  Tersewire uninstalled.\n'
	printf '======================================================================\n'
	printf '  Your data was preserved at:\n'
	printf '    %s\n' "$DATA_DIR"
	printf '\n'
	printf '  To permanently delete all database & media files, run manually:\n'
	printf '    sudo rm -rf %s\n' "$DATA_DIR"
	printf '======================================================================\n'
	printf '\n'
}

main() {
	parse_args "$@"
	detect_platform

	if [ "$UNINSTALL" -eq 1 ]; then
		do_uninstall
		exit 0
	fi

	# Determine target binary path when non-root with --no-systemd
	if [ "$NO_SYSTEMD" -eq 1 ] && [ "$(id -u)" -ne 0 ] && [ ! -w /usr/local/bin ]; then
		BIN_PATH="${HOME}/.local/bin/tersewire"
	fi

	if [ "$NO_SYSTEMD" -eq 0 ] && [ "$OS" = "linux" ] && [ "$(id -u)" -ne 0 ]; then
		die "Please run with sudo (or pass --no-systemd for an unprivileged install)."
	fi

	BUILD_TMP="$(mktemp -d "${TMPDIR:-/tmp}/tersewire-install.XXXXXX")"

	ensure_base_tools
	ensure_postgres_binaries
	ensure_go
	ensure_node_and_pnpm

	src_dir="$(resolve_source_dir)"
	build_and_install_binary "$src_dir"
	ensure_user_and_data_dir

	if [ "$NO_SYSTEMD" -eq 0 ] && has_systemd; then
		install_systemd_service
		wait_for_health
		print_success_banner
	else
		if [ "$NO_SYSTEMD" -eq 0 ] && [ "$OS" = "linux" ]; then
			warn "systemd is not active on this host; skipping service installation."
		fi
		print_no_systemd_banner
	fi
}

main "$@"
