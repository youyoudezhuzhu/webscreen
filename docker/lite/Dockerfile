ARG TARGETARCH
ARG BINARY_PATH=dist/webscreen-linux-${TARGETARCH}

FROM alpine:latest

RUN apk add --no-cache android-tools

WORKDIR /app
ARG BINARY_PATH
COPY ${BINARY_PATH} /app/webscreen

RUN chmod +x /app/webscreen

ENV PIN="123456"
ENV PORT=8079
ENV webscreen_datadir=/data
VOLUME ["/data"]
EXPOSE $PORT

# PIN 为 6 位数字时启用认证；留空或写 DISABLED 表示显式关闭认证。
ENTRYPOINT ["sh", "-c", "mkdir -p ${webscreen_datadir}; if [ -n \"${PIN}\" ] && [ \"${PIN}\" != DISABLED ]; then exec ./webscreen -host 0.0.0.0 -port ${PORT} -logfile ${webscreen_datadir}/webscreen.log -pin \"${PIN}\"; else echo '[Init] WARNING: authentication is DISABLED'; exec ./webscreen -host 0.0.0.0 -port ${PORT} -logfile ${webscreen_datadir}/webscreen.log -no-auth; fi"]