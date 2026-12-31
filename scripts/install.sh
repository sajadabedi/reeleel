#!/usr/bin/env bash
set -euo pipefail

# Reeleel idempotent installer & upgrader
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/sajadabedi/reeleel/v0.10.0/scripts/install.sh | bash
#   NONINTERACTIVE=1 JELLYFIN_URL=http://jellyfin:8096 JELLYFIN_API_KEY=... bash install.sh
#   NONINTERACTIVE=1 EMBY_URL=http://emby:8096 EMBY_API_KEY=... bash install.sh
#   NONINTERACTIVE=1 PLEX_URL=http://plex:32400 PLEX_TOKEN=... TMDB_API_KEY=... bash install.sh
#   NONINTERACTIVE=1 SILO_URL=http://silo:8080 SILO_API_KEY=... bash install.sh

DEFAULT_IMAGE_REPO="ghcr.io/sajadabedi/reeleel"
DEFAULT_IMAGE_TAG="v0.10.0"
DEFAULT_INSTALL_DIR="${HOME}/docker/reeleel"

log_info() { printf '[info] %s\n' "$*"; }
log_warn() { printf '[warn] %s\n' "$*" >&2; }
log_err()  { printf '[error] %s\n' "$*" >&2; }
die()      { log_err "$*"; exit 1; }

has_tty() {
  [[ "${NONINTERACTIVE:-0}" != "1" ]] && (: </dev/tty) 2>/dev/null
}

normalize_flag() {
  printf '%s' "$1" | tr '[:upper:]' '[:lower:]' | tr -d '[:space:]'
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
  local env_host_media="${HOST_MEDIA_PATH:-}"
  local env_media_path="${MEDIA_PATH:-}"
  local env_auto_mode="${AUTO_DOWNLOAD_MODE:-}"
  local env_auto_download="${AUTO_DOWNLOAD:-}"
  local env_max_height="${MAX_HEIGHT:-}"
  local env_trailer_mode="${TRAILER_DOWNLOAD_MODE:-}"
  local env_trailer_langs="${TRAILER_LANGUAGES:-}"
  local env_trailer_strict="${TRAILER_LANGUAGE_STRICT:-}"
  local env_season_trailers="${SEASON_TRAILERS:-}"
  local env_tmdb_key="${TMDB_API_KEY:-}"
  local env_docker_net="${DOCKER_NETWORK:-}"
  local env_listen_port="${LISTEN_PORT:-}"
  local env_tz="${TZ:-}"
  local env_puid="${PUID:-}"
  local env_pgid="${PGID:-}"
  local env_scan_interval="${SCAN_INTERVAL:-}"
  local env_startup_delay="${STARTUP_SCAN_DELAY:-}"
  local env_concurrency="${CONCURRENCY:-}"
  local env_download_delay="${DOWNLOAD_DELAY:-}"
  local env_trailer_dir="${TRAILER_DIR_NAME:-}"
  local env_log_level="${LOG_LEVEL:-}"
  local env_webhook_secret="${WEBHOOK_SECRET:-}"
  local env_trailer_filename="${TRAILER_FILENAME:-}"
  local env_command_timeout="${COMMAND_TIMEOUT:-}"
  local env_probe_timeout="${PROBE_TIMEOUT:-}"
  local env_file_mode="${FILE_MODE:-}"
  local env_service_token="${SERVICE_API_TOKEN:-}"
  local env_image_repo="${IMAGE_REPO:-$DEFAULT_IMAGE_REPO}"
  local env_image_tag="${IMAGE_TAG:-$DEFAULT_IMAGE_TAG}"
  local skip_pull="${SKIP_PULL:-false}"

  if has_tty && [[ -z "${INSTALL_DIR:-}" ]]; then
    install_dir="$(prompt_value "Install directory" "$install_dir")"
    existing_env="${install_dir}/.env"
  fi

  local server_type="jellyfin"
  local has_jf=0 has_emby=0 has_plex=0 has_silo=0
  if [[ -n "${JELLYFIN_URL:-}${JELLYFIN_API_KEY:-}" ]]; then has_jf=1; fi
  if [[ -n "${EMBY_URL:-}${EMBY_API_KEY:-}" ]]; then has_emby=1; fi
  if [[ -n "${PLEX_URL:-}${PLEX_TOKEN:-}" ]]; then has_plex=1; fi
  if [[ -n "${SILO_URL:-}${SILO_API_KEY:-}" ]]; then has_silo=1; fi
  if (( has_jf + has_emby + has_plex + has_silo > 1 )); then
    die "Configure one media server: Jellyfin, Emby, Plex, or Silo."
  elif (( has_emby == 1 )); then
    server_type="emby"
  elif (( has_plex == 1 )); then
    server_type="plex"
  elif (( has_silo == 1 )); then
    server_type="silo"
  elif (( has_jf == 0 )); then
    if [[ -n "$(read_existing_env_var "$existing_env" "EMBY_URL" || true)" ]]; then
      server_type="emby"
    elif [[ -n "$(read_existing_env_var "$existing_env" "PLEX_URL" || true)" ]]; then
      server_type="plex"
    elif [[ -n "$(read_existing_env_var "$existing_env" "SILO_URL" || true)" ]]; then
      server_type="silo"
    fi
    if has_tty; then
      server_type="$(prompt_value "Media server (jellyfin/emby/plex/silo)" "$server_type")"
    fi
  fi
  server_type="$(printf '%s' "$server_type" | tr '[:upper:]' '[:lower:]' | tr -d '[:space:]')"
  local server_label url_var key_var key_label default_port default_trailer_dir
  case "$server_type" in
    jellyfin)
      server_label="Jellyfin"; url_var="JELLYFIN_URL"; key_var="JELLYFIN_API_KEY"
      key_label="Jellyfin API Key"; default_port="8096"; default_trailer_dir="trailers"
      ;;
    emby)
      server_label="Emby"; url_var="EMBY_URL"; key_var="EMBY_API_KEY"
      key_label="Emby API Key"; default_port="8096"; default_trailer_dir="trailers"
      ;;
    plex)
      server_label="Plex"; url_var="PLEX_URL"; key_var="PLEX_TOKEN"
      key_label="Plex Token"; default_port="32400"; default_trailer_dir="Trailers"
      ;;
    silo)
      server_label="Silo"; url_var="SILO_URL"; key_var="SILO_API_KEY"
      key_label="Silo API Key"; default_port="8080"; default_trailer_dir="trailers"
      ;;
    *) die "Media server must be jellyfin, emby, plex, or silo." ;;
  esac
  local env_server_url="${!url_var:-}"
  local env_server_key="${!key_var:-}"

  local old_host_media="" old_media_path="" old_mappings=""
  local old_auto_mode="" old_auto_dl="" old_max_height="" old_trailer_mode="" old_trailer_langs="" old_trailer_strict="" old_season_trailers="" old_tmdb="" old_net="" old_port="" old_tz="" old_token=""
  local old_puid="" old_pgid="" old_scan_interval="" old_startup_delay="" old_concurrency="" old_download_delay="" old_trailer_dir="" old_log_level="" old_webhook_secret="" old_trailer_filename="" old_command_timeout="" old_probe_timeout="" old_file_mode=""
  if [[ -f "$existing_env" ]]; then
    log_info "Found existing configuration in ${existing_env}; preserving defaults for upgrade."
    old_host_media="$(read_existing_env_var "$existing_env" "HOST_MEDIA_PATH" || true)"
    old_media_path="$(read_existing_env_var "$existing_env" "MEDIA_PATH" || true)"
    old_mappings="$(read_existing_env_var "$existing_env" "MEDIA_PATH_MAPPINGS" || true)"
    old_auto_mode="$(read_existing_env_var "$existing_env" "AUTO_DOWNLOAD_MODE" || true)"
    old_auto_dl="$(read_existing_env_var "$existing_env" "AUTO_DOWNLOAD" || true)"
    old_max_height="$(read_existing_env_var "$existing_env" "MAX_HEIGHT" || true)"
    old_trailer_mode="$(read_existing_env_var "$existing_env" "TRAILER_DOWNLOAD_MODE" || true)"
    old_trailer_langs="$(read_existing_env_var "$existing_env" "TRAILER_LANGUAGES" || true)"
    old_trailer_strict="$(read_existing_env_var "$existing_env" "TRAILER_LANGUAGE_STRICT" || true)"
    old_season_trailers="$(read_existing_env_var "$existing_env" "SEASON_TRAILERS" || true)"
    old_tmdb="$(read_existing_env_var "$existing_env" "TMDB_API_KEY" || true)"
    old_net="$(read_existing_env_var "$existing_env" "DOCKER_NETWORK" || true)"
    old_port="$(read_existing_env_var "$existing_env" "LISTEN_PORT" || true)"
    old_tz="$(read_existing_env_var "$existing_env" "TZ" || true)"
    old_token="$(read_existing_env_var "$existing_env" "SERVICE_API_TOKEN" || true)"
    old_puid="$(read_existing_env_var "$existing_env" "PUID" || true)"
    old_pgid="$(read_existing_env_var "$existing_env" "PGID" || true)"
    old_scan_interval="$(read_existing_env_var "$existing_env" "SCAN_INTERVAL" || true)"
    old_startup_delay="$(read_existing_env_var "$existing_env" "STARTUP_SCAN_DELAY" || true)"
    old_concurrency="$(read_existing_env_var "$existing_env" "CONCURRENCY" || true)"
    old_download_delay="$(read_existing_env_var "$existing_env" "DOWNLOAD_DELAY" || true)"
    old_trailer_dir="$(read_existing_env_var "$existing_env" "TRAILER_DIR_NAME" || true)"
    old_log_level="$(read_existing_env_var "$existing_env" "LOG_LEVEL" || true)"
    old_webhook_secret="$(read_existing_env_var "$existing_env" "WEBHOOK_SECRET" || true)"
    old_trailer_filename="$(read_existing_env_var "$existing_env" "TRAILER_FILENAME" || true)"
    old_command_timeout="$(read_existing_env_var "$existing_env" "COMMAND_TIMEOUT" || true)"
    old_probe_timeout="$(read_existing_env_var "$existing_env" "PROBE_TIMEOUT" || true)"
    old_file_mode="$(read_existing_env_var "$existing_env" "FILE_MODE" || true)"
  fi

  local server_url="${env_server_url:-$(read_existing_env_var "$existing_env" "$url_var" || true)}"
  local server_key="${env_server_key:-$(read_existing_env_var "$existing_env" "$key_var" || true)}"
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
    legacy_auto_download="$(normalize_flag "$legacy_auto_download")"
    case "$legacy_auto_download" in
      true) auto_download_mode="all" ;;
      false) auto_download_mode="off" ;;
      "") auto_download_mode="new" ;;
      *) die "AUTO_DOWNLOAD must be 'true' or 'false'." ;;
    esac
  fi
  auto_download_mode="$(normalize_flag "$auto_download_mode")"
  local max_height="${env_max_height:-${old_max_height:-1080}}"
  local trailer_download_mode
  trailer_download_mode="$(normalize_flag "${env_trailer_mode:-${old_trailer_mode:-all}}")"
  local trailer_languages="${env_trailer_langs:-${old_trailer_langs:-en}}"
  local trailer_language_strict
  trailer_language_strict="$(normalize_flag "${env_trailer_strict:-${old_trailer_strict:-false}}")"
  local season_trailers
  season_trailers="$(normalize_flag "${env_season_trailers:-${old_season_trailers:-false}}")"
  local tmdb_api_key="${env_tmdb_key:-${old_tmdb:-}}"
  local docker_network="${env_docker_net:-${old_net:-}}"
  local listen_port="${env_listen_port:-${old_port:-7890}}"
  local detected_tz
  detected_tz="$(detect_timezone)"
  local tz_val="${env_tz:-${old_tz:-$detected_tz}}"
  local puid pgid
  puid="${env_puid:-${old_puid:-$(id -u)}}"
  pgid="${env_pgid:-${old_pgid:-$(id -g)}}"
  local scan_interval="${env_scan_interval:-${old_scan_interval:-30m}}"
  local startup_scan_delay="${env_startup_delay:-${old_startup_delay:-30s}}"
  local concurrency="${env_concurrency:-${old_concurrency:-1}}"
  local download_delay="${env_download_delay:-${old_download_delay:-2m}}"
  if [[ "$server_type" == "plex" && "$old_trailer_dir" == "trailers" && -z "${TRAILER_DIR_NAME:-}" && -z "$(read_existing_env_var "$existing_env" "PLEX_URL" || true)" ]]; then
    log_warn "On case-sensitive filesystems, rename existing trailers/ folders to Trailers/ for Plex. The installer leaves media files untouched."
    old_trailer_dir=""
  fi
  local trailer_dir_name="${env_trailer_dir:-${old_trailer_dir:-$default_trailer_dir}}"
  local log_level="${env_log_level:-${old_log_level:-info}}"
  local webhook_secret="${env_webhook_secret:-${old_webhook_secret:-}}"
  local trailer_filename="${env_trailer_filename:-${old_trailer_filename:-}}"
  local command_timeout="${env_command_timeout:-${old_command_timeout:-}}"
  local probe_timeout="${env_probe_timeout:-${old_probe_timeout:-}}"
  local file_mode="${env_file_mode:-${old_file_mode:-}}"
  local service_token="${env_service_token:-${old_token:-}}"

  if has_tty; then
    [[ -n "$env_server_url" ]] || server_url="$(prompt_value "$server_label URL (e.g. http://${server_type}:${default_port})" "$server_url")"
    if [[ -z "$env_server_key" ]]; then
      local key_present="false"
      [[ -n "$server_key" ]] && key_present="true"
      local entered_key
      entered_key="$(prompt_secret "$key_label" "$key_present")"
      server_key="${entered_key:-$server_key}"
    fi
    if [[ "$server_type" == "plex" && -z "$env_tmdb_key" ]]; then
      local tmdb_present="false"
      [[ -n "$tmdb_api_key" ]] && tmdb_present="true"
      local entered_tmdb
      entered_tmdb="$(prompt_secret "TMDb API Key (required for automatic Plex trailer discovery)" "$tmdb_present")"
      tmdb_api_key="${entered_tmdb:-$tmdb_api_key}"
    fi
    [[ -n "$env_host_media" ]] || host_media_path="$(prompt_value "Host media path" "$host_media_path")"
    [[ -n "$env_media_path" ]] || media_path="$(prompt_value "Container media path" "$media_path")"
    [[ -n "$env_auto_mode" || -n "$env_auto_download" ]] || auto_download_mode="$(prompt_value "Automatic trailer mode (new/all/off)" "$auto_download_mode")"
    [[ -n "$env_max_height" ]] || max_height="$(prompt_value "Maximum trailer height (720 or 1080)" "$max_height")"
    [[ -n "$env_docker_net" ]] || docker_network="$(prompt_value "External Docker network name if $server_label uses container DNS (optional)" "$docker_network")"
  fi

  auto_download_mode="$(normalize_flag "$auto_download_mode")"

  [[ -n "$server_url" ]] || die "$url_var is required."
  [[ -n "$server_key" ]] || die "$key_var is required."
  [[ "$server_url" =~ ^https?:// ]] || die "$url_var must begin with http:// or https://."
  [[ "$max_height" == "720" || "$max_height" == "1080" ]] || die "MAX_HEIGHT must be 720 or 1080."
  case "$auto_download_mode" in
    new|all|off) ;;
    *) die "AUTO_DOWNLOAD_MODE must be 'new', 'all', or 'off'." ;;
  esac
  case "$trailer_download_mode" in
    all|best) ;;
    *) die "TRAILER_DOWNLOAD_MODE must be 'all' or 'best'." ;;
  esac
  case "$trailer_language_strict" in
    true|false) ;;
    *) die "TRAILER_LANGUAGE_STRICT must be 'true' or 'false'." ;;
  esac
  case "$season_trailers" in
    true|false) ;;
    *) die "SEASON_TRAILERS must be 'true' or 'false'." ;;
  esac
  if [[ "$server_type" == "plex" && -z "$tmdb_api_key" ]]; then
    log_warn "Plex does not expose remote trailer URLs; set TMDB_API_KEY in ${install_dir}/.env for automatic trailer discovery."
  fi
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
${url_var}=${server_url}
${key_var}=${server_key}
HOST_MEDIA_PATH=${host_media_path}
MEDIA_PATH=${media_path}
MEDIA_PATH_MAPPINGS=${MEDIA_PATH_MAPPINGS-${old_mappings}}
PUID=${puid}
PGID=${pgid}
LISTEN_PORT=${listen_port}
SERVICE_API_TOKEN=${service_token}
TMDB_API_KEY=${tmdb_api_key}
AUTO_DOWNLOAD_MODE=${auto_download_mode}
SCAN_INTERVAL=${scan_interval}
STARTUP_SCAN_DELAY=${startup_scan_delay}
CONCURRENCY=${concurrency}
MAX_HEIGHT=${max_height}
DOWNLOAD_DELAY=${download_delay}
TRAILER_DIR_NAME=${trailer_dir_name}
TRAILER_DOWNLOAD_MODE=${trailer_download_mode}
TRAILER_LANGUAGES=${trailer_languages}
TRAILER_LANGUAGE_STRICT=${trailer_language_strict}
SEASON_TRAILERS=${season_trailers}
LOG_LEVEL=${log_level}
TZ=${tz_val}
DOCKER_NETWORK=${docker_network}
IMAGE_REPO=${env_image_repo}
IMAGE_TAG=${env_image_tag}
EOF
    if [[ -n "$webhook_secret" ]]; then
      printf 'WEBHOOK_SECRET=%s\n' "$webhook_secret" >>"$env_tmp"
    fi
    if [[ -n "$trailer_filename" ]]; then
      printf 'TRAILER_FILENAME=%s\n' "$trailer_filename" >>"$env_tmp"
    fi
    if [[ -n "$command_timeout" ]]; then
      printf 'COMMAND_TIMEOUT=%s\n' "$command_timeout" >>"$env_tmp"
    fi
    if [[ -n "$probe_timeout" ]]; then
      printf 'PROBE_TIMEOUT=%s\n' "$probe_timeout" >>"$env_tmp"
    fi
    if [[ -n "$file_mode" ]]; then
      printf 'FILE_MODE=%s\n' "$file_mode" >>"$env_tmp"
    fi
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
    log_info "Readiness check passed: $server_label, media path, database, and binaries are ready."
  else
    log_warn "Readiness check returned HTTP ${ready_code} ($server_label may be unreachable or on another Docker network)."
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
