# syntax=docker/dockerfile:1
FROM python:3.12-slim AS build
WORKDIR /app
COPY src/requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt

FROM python:3.12-slim
LABEL redline.managed=true
WORKDIR /app
COPY --from=build /usr/local/lib/python3.12/site-packages /usr/local/lib/python3.12/site-packages
COPY --from=build /usr/local/bin /usr/local/bin
COPY src/ .
EXPOSE 8080
ENV PORT=8080
CMD ["sh", "-c", "uvicorn ${APP_MODULE:-app}:app --host 0.0.0.0 --port ${PORT}"]
