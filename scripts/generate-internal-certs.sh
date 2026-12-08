#!/usr/bin/env bash
set -euo pipefail

# Generise interni Root CA i potpisane TLS sertifikate za sve mikroservise 
# Pokretanje iz root-a projekta: ./scripts/generate-internal-certs.sh

CERT_DIR="${1:-certs}"
mkdir -p "$CERT_DIR"

CA_KEY="$CERT_DIR/ca.key"
CA_CRT="$CERT_DIR/ca.crt"

if [[ ! -f "$CA_KEY" || ! -f "$CA_CRT" ]]; then
  echo "[TLS] Generisem interni Root CA ($CA_CRT)..."
  openssl ecparam -name prime256v1 -genkey -noout -out "$CA_KEY"
  openssl req -x509 -new -nodes -key "$CA_KEY" -sha256 -days 365 \
    -subj "/O=Secure File Storage/CN=SecureFileStorage-Internal-CA" \
    -addext "basicConstraints=critical,CA:TRUE" \
    -addext "keyUsage=critical,keyCertSign,cRLSign" \
    -out "$CA_CRT"
else
  echo "[TLS] Postojeci Root CA pronadjen ($CA_CRT) — koristim ga za potpisivanje."
fi

SERVICES=(
  "users-service"
  "files-service"
  "sharing-service"
  "notifications-service"
  "analytics-service"
)

for SVC in "${SERVICES[@]}"; do
  KEY="$CERT_DIR/$SVC.key"
  CSR="$CERT_DIR/$SVC.csr"
  CRT="$CERT_DIR/$SVC.crt"
  EXT="$CERT_DIR/$SVC.ext"

  echo "[TLS] Generisem sertifikat za $SVC..."
  openssl ecparam -name prime256v1 -genkey -noout -out "$KEY"
  openssl req -new -key "$KEY" -subj "/O=Secure File Storage/CN=$SVC" -out "$CSR"

  cat > "$EXT" <<EOF
authorityKeyIdentifier=keyid,issuer
basicConstraints=CA:FALSE
keyUsage=digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
subjectAltName=DNS:$SVC,DNS:localhost,IP:127.0.0.1
EOF

  openssl x509 -req -in "$CSR" -CA "$CA_CRT" -CAkey "$CA_KEY" -CAcreateserial \
    -out "$CRT" -days 365 -sha256 -extfile "$EXT" 2>/dev/null

  rm -f "$CSR" "$EXT"
done

rm -f "$CERT_DIR/ca.srl"

# Dozvole za citanje ne-root korisniku ('app') unutar Docker kontejnera
chmod 644 "$CERT_DIR"/*.crt "$CERT_DIR"/*.key

echo "[TLS] Gotovo! Generisani sertifikati u '$CERT_DIR/'."

