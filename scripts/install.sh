#!/usr/bin/env bash
set -euo pipefail

# Reeleel idempotent installer & upgrader
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/sajadabedi/reeleel/v0.4.0/scripts/install.sh | bash
#   NONINTERACTIVE=1 JELLYFIN_URL=http://jellyfin:8096 JELLYFIN_API_KEY=... bash install.sh

DEFAULT_IMAGE_REPO="ghcr.io/sajadabedi/reeleel"
DEFAULT_IMAGE_TAG="v0.4.0"
DEFAULT_INSTALL_DIR="${HOME}/docker/reeleel"

log_info() { printf '[info] %s\n' "$*"; }
log_warn() { printf '[warn] %s\n' "$*" >&2; }
log_err()  { printf '[error] %s\n' "$*" >&2; }
die()      { log_err "$*"; exit 1; }

has_tty() {
  [[ "${NONINTERACTIVE:-0}" != "1" ]] && (: </dev/tty) 2>/dev/null
}

read_existing_env_var() {
  local file="$1"
  local key="$2"
  [[ -f "$file" ]] || return 1
  local line
  line="$(grep -E "^${key}=" "$file" | tail -n 1 || true)"
  [[ -n "$line" ]] || return 1
  local val="${line#*=}"
  val="${val%\"}"
  val="${val#\"}"
  val="${val%\'}"
  val="${val#\'}"
  printf '%s' "$val"
}

generate_token() {
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -hex 32
  else
    head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'
  fi
}

detect_timezone() {
  local tz=""
  if [[ -f /etc/timezone ]]; then
    tz="$(tr -d '[:space:]' </etc/timezone 2>/dev/null || true)"
  elif [[ -L /etc/localtime ]]; then
    local target
    target="$(readlink /etc/localtime 2>/dev/null || true)"
    if [[ "$target" == *zoneinfo/* ]]; then
      tz="${target#*zoneinfo/}"
    fi
  fi
  printf '%s' "${tz:-UTC}"
}

prompt_value() {
  local prompt_text="$1"
  local default_val="${2:-}"
  local reply=""
  if [[ -n "$default_val" ]]; then
    printf '%s [%s]: ' "$prompt_text" "$default_val" >/dev/tty
  else
    printf '%s: ' "$prompt_text" >/dev/tty
  fi
  IFS= read -r reply </dev/tty || true
  if [[ -z "$reply" ]]; then
    printf '%s' "$default_val"
  else
    printf '%s' "$reply"
  fi
}

prompt_secret() {
  local prompt_text="$1"
  local has_existing="${2:-false}"
  local reply=""
  if [[ "$has_existing" == "true" ]]; then
    printf '%s [leave blank to keep existing]: ' "$prompt_text" >/dev/tty
  else
    printf '%s: ' "$prompt_text" >/dev/tty
  fi
  IFS= read -rs reply </dev/tty || true
  printf '\n' >/dev/tty
  printf '%s' "$reply"
}

check_prereqs() {
  command -v docker >/dev/null 2>&1 || die "Docker is required. Install Docker first."
  docker compose version >/dev/null 2>&1 || die "Docker Compose v2 ('docker compose') is required."
  command -v curl >/dev/null 2>&1 || die "curl is required."

  local raw_arch
  raw_arch="$(uname -m)"
  case "$raw_arch" in
    x86_64|amd64)
      log_info "Detected architecture: linux/amd64 ($raw_arch)"
      ;;
    aarch64|arm64)
      log_info "Detected architecture: linux/arm64 ($raw_arch)"
      ;;
    *)
      die "Unsupported CPU architecture: $raw_arch (supported: amd64, arm64)"
      ;;
  esac
}

main() {
  check_prereqs

  local install_dir="${INSTALL_DIR:-$DEFAULT_INSTALL_DIR}"
  local existing_env="${install_dir}/.env"

  # Preserve caller environment variables before checking existing .env defaults.
  local env_jellyfin_url="${JELLYFIN_URL:-}"
  local env_jellyfin_key="${JELLYFIN_API_KEY:-}"
  local env_host_media="${HOST_MEDIA_PATH:-}"
  local env_media_path="${MEDIA_PATH:-}"
  local env_auto_mode="${AUTO_DOWNLOAD_MODE:-}"
  local env_auto_download="${AUTO_DOWNLOAD:-}"
  local env_max_height="${MAX_HEIGHT:-}"
  local env_trailer_langs="${TRAILER_LANGUAGES:-}"
  local env_trailer_strict="${TRAILER_LANGUAGE_STRICT:-}"
  local env_season_trailers="${SEASON_TRAILERS:-}"
  local env_tmdb_key="${TMDB_API_KEY:-}"
  local env_docker_net="${DOCKER_NETWORK:-}"
  local env_listen_port="${LISTEN_PORT:-}"
  local env_tz="${TZ:-}"
  local env_puid="${PUID:-}"
  local env_pgid="${PGID:-}"
  local env_service_token="${SERVICE_API_TOKEN:-}"
  local env_image_repo="${IMAGE_REPO:-$DEFAULT_IMAGE_REPO}"
  local env_image_tag="${IMAGE_TAG:-$DEFAULT_IMAGE_TAG}"
  local skip_pull="${SKIP_PULL:-false}"

  if has_tty && [[ -z "${INSTALL_DIR:-}" ]]; then
    install_dir="$(prompt_value "Install directory" "$install_dir")"
    existing_env="${install_dir}/.env"
  fi

  local old_jellyfin_url="" old_jellyfin_key="" old_host_media="" old_media_path=""
  local old_auto_mode="" old_auto_dl="" old_max_height="" old_trailer_langs="" old_trailer_strict="" old_season_trailers="" old_tmdb="" old_net="" old_port="" old_tz="" old_token=""
  if [[ -f "$existing_env" ]]; then
    log_info "Found existing configuration in ${existing_env}; preserving defaults for upgrade."
    old_jellyfin_url="$(read_existing_env_var "$existing_env" "JELLYFIN_URL" || true)"
    old_jellyfin_key="$(read_existing_env_var "$existing_env" "JELLYFIN_API_KEY" || true)"
    old_host_media="$(read_existing_env_var "$existing_env" "HOST_MEDIA_PATH" || true)"
    old_media_path="$(read_existing_env_var "$existing_env" "MEDIA_PATH" || true)"
    old_auto_mode="$(read_existing_env_var "$existing_env" "AUTO_DOWNLOAD_MODE" || true)"
    old_auto_dl="$(read_existing_env_var "$existing_env" "AUTO_DOWNLOAD" || true)"
    old_max_height="$(read_existing_env_var "$existing_env" "MAX_HEIGHT" || true)"
    old_trailer_langs="$(read_existing_env_var "$existing_env" "TRAILER_LANGUAGES" || true)"
    old_trailer_strict="$(read_existing_env_var "$existing_env" "TRAILER_LANGUAGE_STRICT" || true)"
    old_season_trailers="$(read_existing_env_var "$existing_env" "SEASON_TRAILERS" || true)"
    old_tmdb="$(read_existing_env_var "$existing_env" "TMDB_API_KEY" || true)"
    old_net="$(read_existing_env_var "$existing_env" "DOCKER_NETWORK" || true)"
    old_port="$(read_existing_env_var "$existing_env" "LISTEN_PORT" || true)"
    old_tz="$(read_existing_env_var "$existing_env" "TZ" || true)"
    old_token="$(read_existing_env_var "$existing_env" "SERVICE_API_TOKEN" || true)"
  fi

  local jellyfin_url="${env_jellyfin_url:-${old_jellyfin_url:-}}"
  local jellyfin_key="${env_jellyfin_key:-${old_jellyfin_key:-}}"
  local host_media_path="${env_host_media:-${old_host_media:-/mnt/media}}"
  local media_path="${env_media_path:-${old_media_path:-/data}}"
  local auto_download_mode="$env_auto_mode"
  local legacy_auto_download=""
  if [[ -z "$auto_download_mode" ]]; then
    if [[ -n "$env_auto_download" ]]; then
      legacy_auto_download="$env_auto_download"
    elif [[ -n "$old_auto_mode" ]]; then
      auto_download_mode="$old_auto_mode"
    else
      legacy_auto_download="$old_auto_dl"
    fi
  fi
  if [[ -z "$auto_download_mode" ]]; then
    case "$legacy_auto_download" in
      true) auto_download_mode="all" ;;
      false) auto_download_mode="off" ;;
      "") auto_download_mode="new" ;;
      *) die "AUTO_DOWNLOAD must be 'true' or 'false'." ;;
    esac
  fi
  local max_height="${env_max_height:-${old_max_height:-1080}}"
  local trailer_languages="${env_trailer_langs:-${old_trailer_langs:-en}}"
  local trailer_language_strict="${env_trailer_strict:-${old_trailer_strict:-false}}"
  local season_trailers="${env_season_trailers:-${old_season_trailers:-false}}"
  local tmdb_api_key="${env_tmdb_key:-${old_tmdb:-}}"
  local docker_network="${env_docker_net:-${old_net:-}}"
  local listen_port="${env_listen_port:-${old_port:-7890}}"
  local detected_tz
  detected_tz="$(detect_timezone)"
  local tz_val="${env_tz:-${old_tz:-$detected_tz}}"
  local puid pgid
  puid="${env_puid:-$(id -u)}"
  pgid="${env_pgid:-$(id -g)}"
  local service_token="${env_service_token:-${old_token:-}}"

  if has_tty; then
    [[ -n "$env_jellyfin_url" ]] || jellyfin_url="$(prompt_value "Jellyfin URL (e.g. http://jellyfin:8096 or http://192.168.1.10:8096)" "$jellyfin_url")"
    if [[ -z "$env_jellyfin_key" ]]; then
      local key_present="false"
      [[ -n "$jellyfin_key" ]] && key_present="true"
      local entered_key
      entered_key="$(prompt_secret "Jellyfin API Key" "$key_present")"
      if [[ -n "$entered_key" ]]; then
        jellyfin_key="$entered_key"
      fi
    fi
    [[ -n "$env_host_media" ]] || host_media_path="$(prompt_value "Host media path" "$host_media_path")"
    [[ -n "$env_media_path" ]] || media_path="$(prompt_value "Container media path (must match Jellyfin's view)" "$media_path")"
    [[ -n "$env_auto_mode" || -n "$env_auto_download" ]] || auto_download_mode="$(prompt_value "Automatic trailer mode (new/all/off)" "$auto_download_mode")"
    [[ -n "$env_max_height" ]] || max_height="$(prompt_value "Maximum trailer height (720 or 1080)" "$max_height")"
    [[ -n "$env_docker_net" ]] || docker_network="$(prompt_value "External Docker network name if Jellyfin uses container DNS (optional)" "$docker_network")"
  fi

  [[ -n "$jellyfin_url" ]] || die "JELLYFIN_URL is required."
  [[ -n "$jellyfin_key" ]] || die "JELLYFIN_API_KEY is required."
  [[ "$jellyfin_url" =~ ^https?:// ]] || die "JELLYFIN_URL must begin with http:// or https://."
  [[ "$max_height" == "720" || "$max_height" == "1080" ]] || die "MAX_HEIGHT must be 720 or 1080."
  case "$auto_download_mode" in
    new|all|off) ;;
    *) die "AUTO_DOWNLOAD_MODE must be 'new', 'all', or 'off'." ;;
  esac
  case "$trailer_language_strict" in
    true|false) ;;
    *) die "TRAILER_LANGUAGE_STRICT must be 'true' or 'false'." ;;
  esac
  case "$season_trailers" in
    true|false) ;;
    *) die "SEASON_TRAILERS must be 'true' or 'false'." ;;
  esac
  if [[ ! -d "$host_media_path" ]]; then
    log_warn "Host media path '${host_media_path}' does not currently exist; verify your media mount before starting downloads."
  fi

  if [[ -z "$service_token" ]]; then
    service_token="$(generate_token)"
    log_info "Generated strong SERVICE_API_TOKEN (saved to ${install_dir}/.env)."
  else
    log_info "Preserved existing SERVICE_API_TOKEN."
  fi

  mkdir -p "${install_dir}/config"

  local env_tmp
  env_tmp="$(mktemp "${install_dir}/.env.tmp.XXXXXX")"
  (
    umask 077
    cat >"$env_tmp" <<EOF
# Reeleel configuration (managed by scripts/install.sh)
JELLYFIN_URL=${jellyfin_url}
JELLYFIN_API_KEY=${jellyfin_key}
HOST_MEDIA_PATH=${host_media_path}
MEDIA_PATH=${media_path}
PUID=${puid}
PGID=${pgid}
LISTEN_PORT=${listen_port}
SERVICE_API_TOKEN=${service_token}
TMDB_API_KEY=${tmdb_api_key}
AUTO_DOWNLOAD_MODE=${auto_download_mode}
SCAN_INTERVAL=30m
STARTUP_SCAN_DELAY=30s
CONCURRENCY=1
MAX_HEIGHT=${max_height}
DOWNLOAD_DELAY=2m
TRAILER_DIR_NAME=trailers
TRAILER_LANGUAGES=${trailer_languages}
TRAILER_LANGUAGE_STRICT=${trailer_language_strict}
SEASON_TRAILERS=${season_trailers}
LOG_LEVEL=info
TZ=${tz_val}
DOCKER_NETWORK=${docker_network}
IMAGE_REPO=${env_image_repo}
IMAGE_TAG=${env_image_tag}
EOF
  )
  chmod 600 "$env_tmp"
  mv "$env_tmp" "${install_dir}/.env"

  local compose_tmp
  compose_tmp="$(mktemp "${install_dir}/docker-compose.yml.tmp.XXXXXX")"
  cat >"$compose_tmp" <<EOF
services:
  reeleel:
    image: ${env_image_repo}:${env_image_tag}
    container_name: reeleel
    restart: unless-stopped
    user: "\${PUID:-1000}:\${PGID:-1000}"
    env_file:
      - .env
    environment:
      CONFIG_PATH: /config
      LISTEN_ADDR: :7890
      COOKIES_FILE: /config/cookies.txt
    volumes:
      - \${HOST_MEDIA_PATH:-/mnt/media}:\${MEDIA_PATH:-/data}:rw
      - ./config:/config
    ports:
      - "127.0.0.1:\${LISTEN_PORT:-7890}:7890"
    mem_limit: 384m
EOF

  if [[ -n "$docker_network" ]]; then
    cat >>"$compose_tmp" <<EOF
    networks:
      - reeleel_jellyfin

networks:
  reeleel_jellyfin:
    external: true
    name: ${docker_network}
EOF
  fi
  chmod 644 "$compose_tmp"
  mv "$compose_tmp" "${install_dir}/docker-compose.yml"

  if [[ "$skip_pull" != "true" && "$skip_pull" != "1" ]]; then
    log_info "Pulling ${env_image_repo}:${env_image_tag}..."
    docker compose -f "${install_dir}/docker-compose.yml" --env-file "${install_dir}/.env" pull
  else
    log_info "Skipping image pull (SKIP_PULL=${skip_pull})."
  fi

  log_info "Starting Reeleel container..."
  docker compose -f "${install_dir}/docker-compose.yml" --env-file "${install_dir}/.env" up -d

  local base_url="http://127.0.0.1:${listen_port}"
  log_info "Waiting for ${base_url}/healthz..."
  local healthy="false"
  for _ in $(seq 1 30); do
    if curl -fsS "${base_url}/healthz" >/dev/null 2>&1; then
      healthy="true"
      break
    fi
    sleep 1
  done
  [[ "$healthy" == "true" ]] || die "Reeleel did not pass /healthz within 30s. Check: docker compose -f ${install_dir}/docker-compose.yml logs"
  log_info "Health check passed (${base_url}/healthz)."

  local ready_out ready_code
  ready_out="$(mktemp)"
  ready_code="$(curl -sS -o "$ready_out" -w '%{http_code}' "${base_url}/readyz" || echo "000")"
  if [[ "$ready_code" == "200" ]]; then
    log_info "Readiness check passed: Jellyfin, media path, database, and binaries are ready."
  else
    log_warn "Readiness check returned HTTP ${ready_code} (Jellyfin may be unreachable or on another Docker network)."
    log_warn "Details: $(cat "$ready_out")"
  fi
  rm -f "$ready_out"

  cat <<EOF

Reeleel is installed in: ${install_dir}
Local API URL:           ${base_url}
Service token location:  ${install_dir}/.env (SERVICE_API_TOKEN, chmod 600)

Useful commands:
  Check status:
    TOKEN=\$(grep '^SERVICE_API_TOKEN=' "${install_dir}/.env" | cut -d= -f2-)
    curl -fsS -H "Authorization: Bearer \$TOKEN" ${base_url}/api/v1/status
  Trigger manual scan (dry-run):
    curl -fsS -X POST -H "Authorization: Bearer \$TOKEN" -H "Content-Type: application/json" -d '{"dry_run":true}' ${base_url}/api/v1/scan
  View logs:
    docker compose -f "${install_dir}/docker-compose.yml" logs -f
EOF
}

main "$@"
