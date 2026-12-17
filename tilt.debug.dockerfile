# Pinned release: golang:1.27.5 (Go; tracking 1.x)
FROM golang@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb
WORKDIR /
COPY ./bin/external-secrets /external-secrets
COPY ./bin/dlv /dlv

ENV HOME=/tmp
USER 1000:1000

EXPOSE 30000

# dlv --listen=:30000 --api-version=2 --headless=true exec /app/build/api
ENTRYPOINT ["/dlv", "--listen=:30000", "--api-version=2", "--headless=true", "--continue=true", "--accept-multiclient=true", "exec", "/external-secrets", "--"]
