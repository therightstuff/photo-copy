#!/usr/bin/env bash
# Run inside the devcontainer; produce a self-contained host executable.
set -euo pipefail
cd "$(dirname "$0")/.."

usage() {
    cat <<'HELP'
Usage: scripts/build-host.sh [OPTIONS] [OS [ARCH]]

Build the standalone host application inside the devcontainer. With no saved
settings, choose your host OS and architecture using the arrow keys. Remembered
choices are reused on later runs; positional arguments override those choices.

Options:
  --configure  Review and change remembered build choices.
  -h, --help   Show this help and exit.
  --           Treat remaining arguments as OS and ARCH.

OS is darwin (macOS), linux, or windows. ARCH is amd64 (Intel/AMD) or arm64
(Apple Silicon/ARM). These describe the host, not the running container.
Settings: PHOTO_COPY_CONFIG_DIR/build.json, or ~/.config/photo-copy/build.json.
Output: dist/photo-copy-OS-ARCH (with .exe for Windows).
HELP
}

configure=false
positionals=()
while [[ $# -gt 0 ]]; do
    case "$1" in
        -h|--help) usage; exit 0 ;;
        --configure) configure=true; shift ;;
        --) shift; positionals+=("$@"); break ;;
        -*) echo "Unknown option: $1. See scripts/build-host.sh --help." >&2; exit 2 ;;
        *) positionals+=("$1"); shift ;;
    esac
done
if [[ ${#positionals[@]} -gt 2 ]]; then
    echo 'Expected at most OS and ARCH. See scripts/build-host.sh --help.' >&2
    exit 2
fi
if [[ ! -f /.dockerenv && ! -f /run/.containerenv ]]; then
    echo 'Run this build inside the devcontainer.' >&2
    exit 1
fi

if [[ ${#positionals[@]} -ge 1 ]]; then
    case "${positionals[0]}" in
        darwin|linux|windows) ;;
        *) echo 'Unsupported host OS. See scripts/build-host.sh --help.' >&2; exit 2 ;;
    esac
fi
if [[ ${#positionals[@]} -ge 2 ]]; then
    case "${positionals[1]}" in
        amd64|arm64) ;;
        *) echo 'Unsupported host architecture. See scripts/build-host.sh --help.' >&2; exit 2 ;;
    esac
fi

config_dir="${PHOTO_COPY_CONFIG_DIR:-$HOME/.config/photo-copy}"
config_file="$config_dir/build.json"
saved="$(python3 - "$config_file" "$configure" <<'PY'
import json, pathlib, sys
path = pathlib.Path(sys.argv[1])
if not path.exists():
    print('\n')
else:
    try:
        data = json.loads(path.read_text())
        host_os, host_arch = data['os'], data['arch']
        if host_os not in ('darwin', 'linux', 'windows') or host_arch not in ('amd64', 'arm64'):
            raise ValueError('unsupported build target')
        print(host_os + '\n' + host_arch)
    except (ValueError, KeyError, TypeError) as error:
        if sys.argv[2] == 'true':
            print('Saved build settings are malformed; guided setup will replace them after valid choices.', file=sys.stderr)
            print('\n')
        else:
            sys.exit(f'Cannot read build settings at {path}: {error}. Run scripts/build-host.sh --configure to replace them.')
    except OSError as error:
        sys.exit(f'Cannot read build settings at {path}: {error}. Correct file access and retry.')
PY
)"
mapfile -t defaults <<< "$saved"
host_os="${positionals[0]:-${defaults[0]:-}}"
host_arch="${positionals[1]:-${defaults[1]:-}}"

choose() {
    local target="$1" current="$2" title="$3" explanation="$4"
    shift 4
    local values=("$@") index=0 choice key sequence rendered=false
    for choice in "${!values[@]}"; do
        if [[ "${values[$choice]}" == "$current" ]]; then index="$choice"; fi
    done
    if [[ ! -t 0 ]]; then
        echo "Missing interactive choice: $title. Supply OS and ARCH explicitly; see scripts/build-host.sh --help." >&2
        return 2
    fi
    printf '%s\n%s\nUse Up/Down, then Enter. Ctrl-C cancels.\n' "$title" "$explanation" >&2
    while true; do
        if [[ "$rendered" == true ]]; then printf '\033[%dA' "${#values[@]}" >&2; fi
        for choice in "${!values[@]}"; do
            if [[ "$choice" -eq "$index" ]]; then printf '\033[2K> %s\n' "${values[$choice]}" >&2
            else printf '\033[2K  %s\n' "${values[$choice]}" >&2; fi
        done
        rendered=true
        if ! IFS= read -rsn1 key; then echo 'Build setup canceled.' >&2; return 1; fi
        case "$key" in
            '') printf -v "$target" '%s' "${values[$index]}"; return 0 ;;
            $'\003') echo 'Build setup canceled.' >&2; return 130 ;;
            $'\e')
                sequence=''
                IFS= read -rsn2 -t 1 sequence || true
                case "$sequence" in
                    '[A'|'OA') index=$(( (index + ${#values[@]} - 1) % ${#values[@]} )) ;;
                    '[B'|'OB') index=$(( (index + 1) % ${#values[@]} )) ;;
                esac
                ;;
        esac
    done
}

if [[ -z "$host_os" || ( "$configure" == true && ${#positionals[@]} -lt 1 ) ]]; then
    choose host_os "$host_os" 'Host operating system' 'Choose the system where you will run the app: darwin means macOS.' darwin linux windows
fi
if [[ -z "$host_arch" || ( "$configure" == true && ${#positionals[@]} -lt 2 ) ]]; then
    choose host_arch "$host_arch" 'Host processor architecture' 'arm64 means Apple Silicon or ARM; amd64 means Intel/AMD 64-bit.' arm64 amd64
fi
case "$host_os/$host_arch" in
    darwin/amd64|darwin/arm64|linux/amd64|linux/arm64|windows/amd64|windows/arm64) ;;
    *) echo 'Unsupported host OS/architecture. See scripts/build-host.sh --help.' >&2; exit 2 ;;
esac

mkdir -p dist
output="dist/photo-copy-$host_os-$host_arch"
if [[ "$host_os" == windows ]]; then output+='.exe'; fi
python3 - "$config_file" "$host_os" "$host_arch" <<'PY'
import json, os, pathlib, sys, tempfile
path = pathlib.Path(sys.argv[1])
path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
with tempfile.NamedTemporaryFile(mode='w', dir=path.parent, delete=False) as output:
    temporary = pathlib.Path(output.name)
    try:
        json.dump({'os': sys.argv[2], 'arch': sys.argv[3]}, output, indent=2)
        output.flush()
        os.fsync(output.fileno())
        output.close()
        os.replace(temporary, path)
    finally:
        temporary.unlink(missing_ok=True)
PY
CGO_ENABLED=0 GOOS="$host_os" GOARCH="$host_arch" go build -tags nodynamic -trimpath -o "$output" ./cmd/photo-copy
printf 'Host executable: %s\nRemembered target: %s/%s. Use --configure to change it.\n' "$output" "$host_os" "$host_arch"
