# Build context: repository root (the service reads the contract schemas in events/schemas/).
#   docker build -f ai-service/Dockerfile .
FROM python:3.12-slim AS base
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 PIP_NO_CACHE_DIR=1 PIP_DISABLE_PIP_VERSION_CHECK=1
WORKDIR /app
COPY ai-service/pyproject.toml ./
COPY ai-service/yt_ai ./yt_ai
RUN pip install . && useradd --uid 10001 --no-create-home yt
COPY events/schemas /app/events/schemas
ENV YT_EVENTS_SCHEMA_DIR=/app/events/schemas
USER yt
EXPOSE 8000
HEALTHCHECK --interval=10s --timeout=3s --retries=6 \
  CMD python -c "import urllib.request,sys; sys.exit(0 if urllib.request.urlopen('http://127.0.0.1:8000/healthz', timeout=2).status == 200 else 1)"
CMD ["uvicorn", "--factory", "yt_ai.main:app_from_env", "--host", "0.0.0.0", "--port", "8000", "--no-access-log"]
