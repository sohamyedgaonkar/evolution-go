FROM evoapicloud/evolution-go:latest
ENV SERVER_PORT=8080 \
    DATABASE_SAVE_MESSAGES=false \
    CONNECT_ON_STARTUP=true \
    LOGTYPE=console \
    WADEBUG=INFO \
    CLIENT_NAME=TouchGrass \
    OS_NAME=Linux \
    WEBHOOK_FILES=false \
    MINIO_ENABLED=false \
    EVENT_IGNORE_GROUP=true \
    EVENT_IGNORE_STATUS=true \
    QRCODE_MAX_COUNT=5
COPY start.sh /app/start.sh
RUN chmod +x /app/start.sh
ENTRYPOINT ["/bin/sh", "/app/start.sh"]