# syntax=docker/dockerfile:1
FROM node:22-alpine AS build
WORKDIR /app
COPY src/package.json ./
RUN npm install --omit=dev --no-audit --no-fund

FROM node:22-alpine
LABEL redline.managed=true
WORKDIR /app
COPY --from=build /app/node_modules /app/node_modules
COPY src/ .
EXPOSE 8080
ENV PORT=8080
CMD ["node", "server.js"]
