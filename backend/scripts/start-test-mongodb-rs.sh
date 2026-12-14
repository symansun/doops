#!/usr/bin/env bash
# Start or stop a disposable single-node TLS MongoDB replica set (rs0) in Docker
# for running Gateway MongoDB integration and E2E tests locally and in CI.
#
# Usage:
#   eval "$(bash backend/scripts/start-test-mongodb-rs.sh start)"
#   ... run tests using $DOOPS_GATEWAY_MONGODB_TEST_URI ...
#   bash backend/scripts/start-test-mongodb-rs.sh stop
set -euo pipefail

ACTION="${1:-start}"
CONTAINER_NAME="${DOOPS_TEST_MONGODB_CONTAINER:-doops-test-mongo-rs0}"
PORT="${DOOPS_TEST_MONGODB_PORT:-27117}"
IMAGE="${DOOPS_TEST_MONGODB_IMAGE:-mongo:8.0}"
STATE_DIR="${DOOPS_TEST_MONGODB_DIR:-/tmp/${CONTAINER_NAME}-tls}"

stop_mongo() {
  docker rm -f "${CONTAINER_NAME}" >/dev/null 2>&1 || true
  rm -rf "${STATE_DIR}"
}

start_mongo() {
  command -v docker >/dev/null 2>&1 || { echo "error: docker is required" >&2; exit 1; }
  command -v openssl >/dev/null 2>&1 || { echo "error: openssl is required" >&2; exit 1; }

  stop_mongo
  mkdir -p "${STATE_DIR}"
  chmod 0755 "${STATE_DIR}"

  cat >"${STATE_DIR}/ca.cnf" <<'EOF'
[req]
distinguished_name = dn
x509_extensions = v3_ca
prompt = no

[dn]
CN = doops-test-mongodb-ca

[v3_ca]
basicConstraints = critical, CA:TRUE
keyUsage = critical, keyCertSign, cRLSign
EOF

  cat >"${STATE_DIR}/server.cnf" <<'EOF'
[req]
distinguished_name = dn
req_extensions = v3_req
prompt = no

[dn]
CN = 127.0.0.1

[v3_req]
basicConstraints = critical, CA:FALSE
keyUsage = critical, digitalSignature, keyEncipherment
extendedKeyUsage = serverAuth, clientAuth
subjectAltName = IP:127.0.0.1, DNS:localhost
EOF

  openssl req -x509 -newkey rsa:2048 -nodes -days 2 \
    -keyout "${STATE_DIR}/ca.key" \
    -out "${STATE_DIR}/ca.pem" \
    -config "${STATE_DIR}/ca.cnf" >/dev/null 2>&1
  openssl req -newkey rsa:2048 -nodes \
    -keyout "${STATE_DIR}/server.key" \
    -out "${STATE_DIR}/server.csr" \
    -config "${STATE_DIR}/server.cnf" >/dev/null 2>&1
  openssl x509 -req -in "${STATE_DIR}/server.csr" \
    -CA "${STATE_DIR}/ca.pem" -CAkey "${STATE_DIR}/ca.key" -CAcreateserial \
    -out "${STATE_DIR}/server.crt" -days 2 \
    -extensions v3_req -extfile "${STATE_DIR}/server.cnf" >/dev/null 2>&1
  cat "${STATE_DIR}/server.key" "${STATE_DIR}/server.crt" >"${STATE_DIR}/server.pem"
  chmod 0644 "${STATE_DIR}/ca.pem" "${STATE_DIR}/server.pem" "${STATE_DIR}/server.key"

  docker run -d \
    --name "${CONTAINER_NAME}" \
    -p "127.0.0.1:${PORT}:${PORT}" \
    -v "${STATE_DIR}:/tls:ro" \
    "${IMAGE}" \
    mongod \
      --replSet rs0 \
      --bind_ip_all \
      --port "${PORT}" \
      --tlsMode requireTLS \
      --tlsCertificateKeyFile /tls/server.pem \
      --tlsCAFile /tls/ca.pem \
      --tlsAllowConnectionsWithoutCertificates \
      --quiet >/dev/null

  ping_ok=0
  for _ in $(seq 1 60); do
    if [[ "$(docker inspect -f '{{.State.Running}}' "${CONTAINER_NAME}" 2>/dev/null || echo false)" != "true" ]]; then
      echo "error: MongoDB container ${CONTAINER_NAME} exited prematurely" >&2
      docker logs "${CONTAINER_NAME}" >&2 || true
      stop_mongo
      exit 1
    fi
    if docker exec "${CONTAINER_NAME}" mongosh --quiet --host 127.0.0.1 --port "${PORT}" --tls --tlsCAFile /tls/ca.pem --eval 'db.adminCommand({ping:1}).ok' >/dev/null 2>&1; then
      ping_ok=1
      break
    fi
    sleep 0.5
  done
  if [[ "${ping_ok}" != "1" ]]; then
    echo "error: MongoDB did not respond to ping on 127.0.0.1:${PORT}" >&2
    docker logs "${CONTAINER_NAME}" >&2 || true
    stop_mongo
    exit 1
  fi

  docker exec "${CONTAINER_NAME}" mongosh --quiet --host 127.0.0.1 --port "${PORT}" --tls --tlsCAFile /tls/ca.pem --eval \
    "try { rs.status(); } catch (e) { rs.initiate({_id: 'rs0', members: [{_id: 0, host: '127.0.0.1:${PORT}'}]}); }" >/dev/null

  ready=0
  for _ in $(seq 1 60); do
    if docker exec "${CONTAINER_NAME}" mongosh --quiet --host 127.0.0.1 --port "${PORT}" --tls --tlsCAFile /tls/ca.pem --eval \
      'const h = db.adminCommand({hello:1}); if (h.isWritablePrimary && h.setName === "rs0") { print("PRIMARY"); }' 2>/dev/null | grep -q PRIMARY; then
      ready=1
      break
    fi
    sleep 0.5
  done
  if [[ "${ready}" != "1" ]]; then
    echo "error: MongoDB replica set rs0 did not become PRIMARY on 127.0.0.1:${PORT}" >&2
    docker logs "${CONTAINER_NAME}" >&2 || true
    stop_mongo
    exit 1
  fi

  URI="mongodb://127.0.0.1:${PORT}/?replicaSet=rs0&tls=true&tlsCAFile=${STATE_DIR}/ca.pem"
  echo "export DOOPS_GATEWAY_MONGODB_TEST_URI='${URI}'"
  echo "export DOOPS_TEST_MONGODB_CA_FILE='${STATE_DIR}/ca.pem'"
  echo "export DOOPS_TEST_MONGODB_CONTAINER='${CONTAINER_NAME}'"
}

case "${ACTION}" in
  start) start_mongo ;;
  stop) stop_mongo ;;
  *)
    echo "usage: $0 [start|stop]" >&2
    exit 2
    ;;
esac
