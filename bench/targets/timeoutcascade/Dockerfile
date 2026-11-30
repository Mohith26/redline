# syntax=docker/dockerfile:1
FROM node:22-alpine AS build
ARG SVC=edge
WORKDIR /app
COPY src/${SVC}/package.json ./
RUN npm install --omit=dev --no-audit --no-fund

FROM node:22-alpine
LABEL redline.managed=true
ARG SVC=edge
WORKDIR /app
COPY --from=build /app/node_modules /app/node_modules
COPY src/${SVC}/ .
EXPOSE 8080
ENV PORT=8080
CMD ["node", "server.js"]
