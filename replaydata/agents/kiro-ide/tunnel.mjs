// tunnel.mjs — a loopback proxy the kiro-ide driver can cut (#2192).
//
//   node tunnel.mjs <port-file> <cut-file>
//
// The driver starts it for a recipe with a `cut_network` step and points this
// run's own Kiro at it with --proxy-server. So a model call can fail in the
// middle of a turn without anything of the host's network being touched.
//
// It takes CONNECT and nothing else: the app opens its encrypted connection
// through it, and the bytes are handed on as they come. It has no key to read
// them with. It writes down two numbers, its port and how many connections the
// cut ended, and prints nothing.
//
// SIGUSR2 cuts: every open connection is dropped, and none is opened after it,
// for good. The count goes to <cut-file>. It ends with its parent, the driver.

import { writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { connect } from "node:net";

const [portFile, cutFile] = process.argv.slice(2);
if (!cutFile) {
  console.error("usage: node tunnel.mjs <port-file> <cut-file>");
  process.exit(2);
}

const open = new Set(); // a function for each connection that ends it
let isCut = false;

const proxy = createServer((_, res) => res.writeHead(405, { connection: "close" }).end());
proxy.on("connect", (req, client, head) => {
  if (isCut) {
    client.destroy();
    return;
  }
  const { hostname, port } = new URL(`http://${req.url}`);
  const server = connect(Number(port || 80), hostname);
  const close = () => { open.delete(close); client.destroy(); server.destroy(); };
  open.add(close);
  for (const socket of [client, server]) socket.on("error", close).on("close", close);
  server.on("connect", () => {
    client.write("HTTP/1.1 200 Connection Established\r\n\r\n");
    server.write(head);
    client.pipe(server).pipe(client);
  });
});

process.on("SIGUSR2", () => {
  isCut = true;
  const ended = open.size;
  for (const close of open) close();
  writeFileSync(cutFile, `${ended}\n`);
});
const parent = process.ppid;
setInterval(() => { if (process.ppid !== parent) process.exit(0); }, 1000);
proxy.listen(0, "127.0.0.1", () => writeFileSync(portFile, `${proxy.address().port}\n`));
