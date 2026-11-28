# ocr

This Bun service belongs to todo.
It uses Hono and Bun 1.4.

Run the service from the application root with `spinup dev`.
Generate the Go client with `spinup g client` when an OpenAPI file is declared.

Run these commands in this directory for local development:

```sh
bun install --frozen-lockfile
bun test
bun run typecheck
bun start
```

The container listens on port 8080.
If you change the port, change the Dockerfile `PORT` value and its command together.
`GET /healthz` returns `ok`.
`POST /v1/sum` accepts `{"values": [1, 2.5]}` and returns `{"sum": 3.5}`.
Run `bun src/healthcheck.ts` to test readiness inside the container.

Keep the package name `service` to preserve the lockfile and the Docker build.
