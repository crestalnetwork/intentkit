#!/bin/sh
set -eu
: "${BASIC_AUTH_USER:?required}" "${BASIC_AUTH_PASSWORD:?required}"

GENERATED="/tmp/Caddyfile"

# Start building the Caddyfile
{
  echo "${APP_DOMAIN} {"
  echo "	tls ${TLS_EMAIL}"

  # Terminate Basic Auth at the gateway. RustFS expects S3 authorization.
  HASH=$(caddy hash-password --plaintext "$BASIC_AUTH_PASSWORD")
  echo "	basic_auth * {"
  # Use printf to avoid shell interpretation of $ in bcrypt hash
  printf '		%s %s\n' "$BASIC_AUTH_USER" "$HASH"
  echo "	}"

  cat <<'ROUTES'
	handle_path /api/* {
		reverse_proxy api:8000 {
			header_up -Authorization
		}
	}
	handle /static/* {
		reverse_proxy rustfs:9000 {
			header_up -Authorization
		}
	}
	handle {
		reverse_proxy frontend:3000 {
			header_up -Authorization
		}
	}
}
ROUTES
} > "$GENERATED"

exec caddy run --config "$GENERATED" --adapter caddyfile
