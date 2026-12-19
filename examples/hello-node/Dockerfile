# Tag only: pin a sha256 digest once pulled with network access.
FROM node:22-alpine

WORKDIR /app

COPY package*.json ./
COPY index.js ./

USER node

EXPOSE 8080

CMD ["node", "index.js"]
