const http = require('http');
const net = require('net');

const PORT = process.env.PORT || 8080;
const DB_URL = process.env.DATABASE_URL || 'not configured';

const server = http.createServer((req, res) => {
  const response = {
    message: 'Hello from minirail!',
    app: 'hello-node',
    port: PORT,
    database: DB_URL.includes('postgresql') ? 'connected' : 'not connected',
    timestamp: new Date().toISOString(),
    path: req.url
  };

  if (req.url === '/db') {
    writeDatabaseProbe(res);
    return;
  }

  res.writeHead(200, { 'Content-Type': 'application/json' });
  res.end(JSON.stringify(response, null, 2));
});

// writeDatabaseProbe checks that DATABASE_URL points at a host that accepts
// TCP. The response never includes the URL, because it holds a password.
function writeDatabaseProbe(res) {
  const databaseURL = process.env.DATABASE_URL || '';
  if (!databaseURL) {
    res.end('DATABASE_URL missing');
    return;
  }
  let parsed;
  try {
    parsed = new URL(databaseURL);
  } catch (error) {
    res.end('database unreachable');
    return;
  }
  const port = Number(parsed.port || 5432);
  const socket = net.connect({ host: parsed.hostname, port: port });
  const finish = (body) => {
    socket.destroy();
    if (!res.writableEnded) {
      res.end(body);
    }
  };
  socket.setTimeout(2000);
  socket.on('connect', () => finish('DATABASE_URL set'));
  socket.on('timeout', () => finish('database unreachable'));
  socket.on('error', () => finish('database unreachable'));
}

server.listen(PORT, () => {
  console.log(`Server running on port ${PORT}`);
  console.log(`Database: ${DB_URL.includes('postgresql') ? 'Connected' : 'Not configured'}`);
});
