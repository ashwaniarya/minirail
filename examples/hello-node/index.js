const http = require('http');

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

  res.writeHead(200, { 'Content-Type': 'application/json' });
  res.end(JSON.stringify(response, null, 2));
});

server.listen(PORT, () => {
  console.log(`Server running on port ${PORT}`);
  console.log(`Database: ${DB_URL.includes('postgresql') ? 'Connected' : 'Not configured'}`);
});
