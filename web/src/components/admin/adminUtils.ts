import type { AdminConfigExport, InviteCode } from '../../types/api';

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let idx = 0;
  let value = bytes;
  while (value >= 1024 && idx < units.length - 1) {
    value /= 1024;
    idx += 1;
  }
  return `${value >= 10 || idx === 0 ? value.toFixed(0) : value.toFixed(1)} ${units[idx]}`;
}

export function formatUptime(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return '0m';
  const days = Math.floor(seconds / 86400);
  const hours = Math.floor((seconds % 86400) / 3600);
  const mins = Math.floor((seconds % 3600) / 60);
  if (days > 0) return `${days}d ${hours}h`;
  if (hours > 0) return `${hours}h ${mins}m`;
  if (mins > 0) return `${mins}m`;
  return `${Math.max(1, Math.floor(seconds))}s`;
}

export function formatEngineLabel(mode: string, kind: 'db' | 'cache'): string {
  if (kind === 'db') {
    if (mode === 'embedded_postgres' || mode === 'embedded') return 'Embedded Postgres';
    if (mode === 'external_postgres' || mode === 'external') return 'External Postgres';
    return mode || 'PostgreSQL';
  }
  if (mode === 'embedded_redis' || mode === 'embedded') return 'Embedded Cache';
  if (mode === 'external_redis' || mode === 'external') return 'External Redis';
  return mode || 'In-Process Cache';
}

export function formatShortDate(iso?: string | null): string {
  if (!iso) return 'Never';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleDateString(undefined, {
    month: 'short',
    day: 'numeric',
    year: 'numeric',
  });
}

export function formatDateTime(iso?: string | null): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString(undefined, {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  });
}

export function getInviteState(inv: InviteCode): 'active' | 'revoked' | 'expired' | 'exhausted' {
  if (inv.revoked_at) return 'revoked';
  if (inv.expires_at && new Date(inv.expires_at).getTime() <= Date.now()) return 'expired';
  if (inv.use_count >= inv.max_uses) return 'exhausted';
  return 'active';
}

export function parseListInput(raw: string): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const part of raw.split(/[\n,]+/)) {
    const trimmed = part.trim();
    if (trimmed && !seen.has(trimmed)) {
      seen.add(trimmed);
      out.push(trimmed);
    }
  }
  return out;
}

export function formatListInput(items?: string[] | null): string {
  if (!items || items.length === 0) return '';
  return items.join('\n');
}

export function triggerJsonDownload(payload: AdminConfigExport, filename: string): void {
  const blob = new Blob([JSON.stringify(payload, null, 2)], {
    type: 'application/json;charset=utf-8',
  });
  const url = URL.createObjectURL(blob);
  const link = document.createElement('a');
  link.href = url;
  link.download = filename;
  document.body.appendChild(link);
  link.click();
  document.body.removeChild(link);
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function normalizeBasePath(basePath: string): string {
  const trimmed = basePath.trim().replace(/\/+$/, '');
  if (!trimmed || trimmed === '/') return '';
  return trimmed.startsWith('/') ? trimmed : `/${trimmed}`;
}

export function generateCaddyfile(domain: string, basePath: string): string {
  const bp = normalizeBasePath(basePath);
  if (bp) {
    return `# Tersewire Automatic HTTPS Caddyfile for ${domain}${bp}
# Enable Trust Proxy in /admin -> Network & TLS when serving behind Caddy.
${domain} {
\thandle ${bp}* {
\t\treverse_proxy 127.0.0.1:8080 {
\t\t\tflush_interval -1
\t\t}
\t}
}`;
  }
  return `# Tersewire Automatic HTTPS Caddyfile for ${domain}
# Enable Trust Proxy in /admin -> Network & TLS when serving behind Caddy.
${domain} {
\treverse_proxy 127.0.0.1:8080 {
\t\tflush_interval -1
\t}
}`;
}

export function generateNginxConfig(
  domain: string,
  basePath: string,
  maxUploadMB: number,
): string {
  const bp = normalizeBasePath(basePath);
  const streamLoc = `${bp}/api/v1/stream`;
  const appLoc = bp ? `${bp}/` : '/';
  const bodySize = Math.max(1, maxUploadMB + 2);

  return `# Tersewire Nginx Reverse-Proxy Configuration for ${domain}${bp}
# Enable Trust Proxy in /admin -> Network & TLS when serving behind Nginx.

upstream tersewire_backend {
    server 127.0.0.1:8080;
    keepalive 32;
}

server {
    listen 80;
    listen [::]:80;
    server_name ${domain};
    return 301 https://$host$request_uri;
}

server {
    listen 443 ssl http2;
    listen [::]:443 ssl http2;
    server_name ${domain};

    ssl_certificate     /etc/letsencrypt/live/${domain}/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/${domain}/privkey.pem;
    ssl_protocols       TLSv1.2 TLSv1.3;

    client_max_body_size ${bodySize}m;

    # Dedicated SSE stream — zero buffering
    location = ${streamLoc} {
        proxy_pass http://tersewire_backend;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Forwarded-Host $host;
        proxy_buffering off;
        proxy_cache off;
        proxy_read_timeout 3600s;
        chunked_transfer_encoding off;
        add_header X-Accel-Buffering no;
    }

    location ${appLoc} {
        proxy_pass http://tersewire_backend;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Forwarded-Host $host;
    }
}`;
}

export function generateHAProxyConfig(domain: string, basePath: string): string {
  const bp = normalizeBasePath(basePath);
  const pathAcl = bp ? `\n    acl is_tersewire_path path_beg ${bp}` : '';
  const useBackendCond = bp ? 'is_tersewire_host is_tersewire_path' : 'is_tersewire_host';

  return `# Tersewire HAProxy Reverse-Proxy Snippet for ${domain}${bp}
# Enable Trust Proxy in /admin -> Network & TLS when serving behind HAProxy.

frontend https_in
    bind *:80
    bind *:443 ssl crt /etc/haproxy/certs/${domain}.pem alpn h2,http/1.1
    http-request redirect scheme https unless { ssl_fc }

    acl is_tersewire_host hdr(host) -i ${domain}${pathAcl}
    acl is_sse path ${bp}/api/v1/stream

    http-request set-header X-Forwarded-Proto https if { ssl_fc }
    http-request set-header X-Forwarded-Host %[req.hdr(Host)]
    http-request set-header X-Real-IP %[src]

    use_backend tersewire_sse if ${useBackendCond} is_sse
    use_backend tersewire_app if ${useBackendCond}

backend tersewire_app
    mode http
    option forwardfor
    server tersewire1 127.0.0.1:8080 check

backend tersewire_sse
    mode http
    option forwardfor
    timeout server 1h
    timeout tunnel 1h
    server tersewire1 127.0.0.1:8080 check`;
}

export function generateSystemdUnit(
  domain: string,
  publicUrl: string,
  basePath: string,
  trustProxy: boolean,
  autoTls: boolean,
): string {
  const bp = normalizeBasePath(basePath);
  const basePathLine = bp ? `\nEnvironment=BASE_PATH=${bp}` : '';
  return `# /etc/systemd/system/tersewire.service
[Unit]
Description=Tersewire Self-Hosted Microblogging Server (${domain})
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=tersewire
Group=tersewire
WorkingDirectory=/var/lib/tersewire
Environment=PORT=8080
Environment=DATA_DIR=/var/lib/tersewire
Environment=MEDIA_DIR=/var/lib/tersewire/media
Environment=PUBLIC_DOMAIN=${domain}
Environment=PUBLIC_URL=${publicUrl}${basePathLine}
Environment=TRUST_PROXY=${trustProxy ? 'true' : 'false'}
Environment=AUTO_TLS=${autoTls ? 'true' : 'false'}
EnvironmentFile=-/etc/tersewire/tersewire.env
ExecStart=/usr/local/bin/tersewire
Restart=always
RestartSec=3
TimeoutStopSec=25
LimitNOFILE=65536
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ReadWritePaths=/var/lib/tersewire

[Install]
WantedBy=multi-user.target`;
}
