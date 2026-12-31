export const routes = {
  direct: 'P2P 直连',
  derp: 'DERP 中继',
  'peer-relay': '节点中继',
  timeout: '探测超时',
  unavailable: '无法测量',
  unknown: '路径未知',
}
export interface StreamOptions {
  adaptive: boolean
  lowLatency: boolean
  systemKeys: 'inherit' | 'fullscreen' | 'never'
  relay?: boolean
  height: number
  bitrate: number
  codec: 'auto' | 'H.264' | 'HEVC'
  yuv444: boolean
  native: boolean
  stats: boolean
}
export interface Device {
  desktop?: 'desktop-pair' | 'desktop-start'
  desktopError?: string
  desktopHealth?: {
    rate: number
    rtt: number
    videoMbps: number
    sequenced: boolean
    lost: number
    unstable: boolean
    next: number
  }
  id: string
  name: string
  ip: string
  os: string
  user: string
  level?: 'readonly' | 'exec' | ''
  manual: boolean
  revoked?: boolean
  online: boolean
  busy: boolean
  supported: boolean
  quality?: {
    route: keyof typeof routes
    rttMs?: number
    region?: string
    measuredAt: string
  }
}
export function latency(ms?: number) {
  if (ms == null) return '—'
  return ms < 1 ? '<1 ms' : Math.round(ms) + ' ms'
}
export const checks = { system: '系统信息', uptime: '运行时间', disk: '磁盘用量' }
export const jobLabels: Record<string, string> = {
  ...checks,
  exec: '远端命令',
  write: '写入文件',
  tunnel: '端口透传',
}
export const statuses = { done: '已完成', running: '运行中', stopped: '已停止', failed: '失败' }
export type Check = keyof typeof checks
export interface Job {
  seq: number
  device: string
  name: string
  actor: string
  check: string
  command: string
  time: string
  status: keyof typeof statuses
  output: string
}
export interface State {
  devices: Device[]
  jobs: Job[]
  warning: string
}
export interface UpdateInfo {
  selection?: string
  current: string
  latest?: string
  available: boolean
  canInstall: boolean
  releaseUrl?: string
  notes?: string
  asset?: string
  publishedAt?: string
  message?: string
  applied?: boolean
}

let owner = location.hash.slice(1)
try {
  if (owner) sessionStorage.setItem('owner', owner)
  else owner = sessionStorage.getItem('owner') || ''
} catch {
  // The launch token still works for this page without web storage.
}
if (location.hash) history.replaceState(null, '', location.pathname)
export async function api<T>(action: string, device = '', user = '', check = ''): Promise<T> {
  return post('/api', { action, device, user, check })
}
export function ownerKey() {
  return owner
}
export async function post<T>(path: string, body: object): Promise<T> {
  const response = await fetch(path, {
    method: 'POST',
    headers: {
      Authorization: 'Bearer ' + ownerKey(),
      'Content-Type': 'application/json',
    },
    body: JSON.stringify(body),
  })
  if (!response.ok) throw new Error((await response.text()).trim())
  return response.status === 204 ? (undefined as T) : response.json()
}
