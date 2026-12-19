# Shared by zeroclaw-chat and the OpenRC start_pre hook.
# An OpenRC debug trace must not expand credentials.
set +x

zeroclaw_private_file() {
    if [ ! -f "$1" ] || [ -L "$1" ] || [ "$(stat -c '%u:%a' "$1")" != '0:600' ]; then
        printf 'ZeroClaw requires a root-owned regular file with mode 0600 at %s\n' "$1" >&2
        return 1
    fi
}

# Read one assignment as data. /opt/.env can contain unrelated settings.
zeroclaw_read_credential() {
    zeroclaw_private_file "$1" || return 1
    LC_ALL=C awk -v field="$2=" -v scoped="${3:-0}" '
        {
            sub(/^[[:space:]]+/, "")
            sub(/^export[[:blank:]]+/, "")
            if (index($0, field) != 1) next
            count++
            value = substr($0, length(field) + 1)
            sub(/[[:blank:]]+#.*/, "", value)
            sub(/[[:space:]]+$/, "", value)
            quote = substr(value, 1, 1)
            if ((quote == "\042" || quote == "\047") && substr(value, length(value)) == quote)
                value = substr(value, 2, length(value) - 2)
        }
        END {
            if (count != 1 || length(value) > 512 || value !~ /^[A-Za-z0-9_+.:\/=-]+$/) exit 1
            if (scoped && value !~ /^ltg_sk_[A-Za-z0-9_-]+$/) exit 1
            print value
        }
    ' "$1" || { printf 'Missing or invalid %s in %s\n' "$2" "$1" >&2; return 1; }
}

zeroclaw_model_env() {
    local marker=/etc/zeroclaw/gateway.active file uri model key scoped
    unset ZEROCLAW_providers__models__custom__telnyx__uri
    unset ZEROCLAW_providers__models__custom__telnyx__model
    unset ZEROCLAW_providers__models__custom__telnyx__api_key
    if [ -e "$marker" ] || [ -L "$marker" ]; then
        zeroclaw_private_file "$marker" || return 1
        if [ -s "$marker" ]; then
            printf '%s must be empty\n' "$marker" >&2
            return 1
        fi
        file=/etc/zeroclaw/gateway.env
        uri=https://llm.telnyx.com/v1
        model=GLM-5.3
        scoped=1
    else
        file=/etc/zeroclaw/telnyx.env
        uri=https://api.telnyx.com/v2/ai/openai
        model=zai-org/GLM-5.3
        scoped=0
    fi
    key=$(zeroclaw_read_credential "$file" ZEROCLAW_providers__models__custom__telnyx__api_key "$scoped") || return 1
    export ZEROCLAW_providers__models__custom__telnyx__uri="$uri" \
           ZEROCLAW_providers__models__custom__telnyx__model="$model" \
           ZEROCLAW_providers__models__custom__telnyx__api_key="$key"
}
