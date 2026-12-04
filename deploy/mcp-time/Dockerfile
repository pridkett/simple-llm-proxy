# The upstream virtualenv points into /root. Relocate its interpreter so
# the supervised server can run as UID 65534 on a read-only root filesystem.
FROM mcp/time@sha256:9c46a918633fb474bf8035e3ee90ebac6bcf2b18ccb00679ac4c179cba0ebfcf
RUN mv /root/.local/share/uv/python/cpython-3.10.18-linux-*-gnu /opt/time-python \
    && ln -sf /opt/time-python/bin/python3.10 /app/.venv/bin/python
USER 65534:65534
