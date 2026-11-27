import { app } from "./app.ts";

const port = Number.parseInt(process.env.PORT ?? "8080", 10);
const server = Bun.serve({ fetch: app.fetch, hostname: "0.0.0.0", port });

console.log(JSON.stringify({ app: "todo", level: "info", port: server.port, service: "ocr", message: "service started" }));

let closing = false;

async function close(signal: "SIGINT" | "SIGTERM"): Promise<void> {
  if (closing) {
    return;
  }
  closing = true;
  try {
    // stop() without force refuses new connections and waits for the requests in flight.
    await server.stop();
  } catch (error) {
    console.error(JSON.stringify({ error: String(error), level: "error", signal, message: "service stop failed" }));
    process.exit(1);
  }
  console.log(JSON.stringify({ level: "info", signal, service: "ocr", message: "service stopped" }));
  process.exit(0);
}

process.on("SIGINT", () => void close("SIGINT"));
process.on("SIGTERM", () => void close("SIGTERM"));
