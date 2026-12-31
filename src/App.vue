<script setup lang="ts">
import { defineAsyncComponent, computed, onMounted, onUnmounted, ref, watch } from 'vue'
import {
  Boxes,
  ListChecks,
  CircleHelp,
  RefreshCw,
  Search,
  ChevronDown,
  ChevronRight,
  Cpu,
  Monitor,
  Server,
  Terminal,
  Play,
  Copy,
  Hand,
  LockKeyhole,
  ShieldCheck,
  X,
  LoaderCircle,
  Activity,
  Check,
  HardDrive,
  Clock3,
  Radio,
  Unplug,
  LayoutGrid,
} from '@lucide/vue'
import BrandMark from './BrandMark.vue'
import RemoteDesktop from './RemoteDesktop.vue'
import {
  api,
  checks,
  jobLabels,
  latency,
  routes,
  statuses,
  type Check as CheckType,
  post,
  type StreamOptions,
  type State,
  type Device,
  type Job,
} from './api'

const ShellTerminal = defineAsyncComponent(() => import('./Terminal.vue'))
const props = defineProps<{ embedded: boolean; managed: boolean; paired: string; hidden?: boolean }>()
defineEmits<{ forget: [device: Device] }>()
interface TerminalEntry {
  device: Device
  session: number
  minimized: boolean
  z: number
  offset: number
}
const terminals = ref<TerminalEntry[]>([])
const activeTerminalId = ref('')
const tiled = ref(false)
let nextZ = 40
let nextOffset = 0
watch(
  () => props.paired,
  () => sync('refresh'),
)
const state = ref<State>({ devices: [], jobs: [], warning: '' })
const filter = ref('all')
const query = ref('')
const selected = ref('')
const historyPage = ref(false)
const help = ref<HTMLDialogElement>()
const check = ref<CheckType>('system')
const icons = { system: Cpu, uptime: Clock3, disk: HardDrive }
const username = ref('')
const error = ref('')
const ready = ref(false)
const refreshing = ref(false)
const changing = ref(false)
const copied = ref('')
const pending = ref(new Set<string>())
const online = computed(() => state.value.devices.filter((d) => d.online).length)
const directCount = computed(
  () => state.value.devices.filter((d) => d.online && d.quality?.route === 'direct').length,
)
const relayedCount = computed(
  () =>
    state.value.devices.filter(
      (d) => d.online && (d.quality?.route === 'derp' || d.quality?.route === 'peer-relay'),
    ).length,
)
const list = computed(() =>
  state.value.devices.filter(
    (d) =>
      (filter.value === 'all' || d.online === (filter.value === 'online')) &&
      [d.ip, d.name, d.os].join(' ').toLowerCase().includes(query.value.trim().toLowerCase()),
  ),
)
const device = computed(() => list.value.find((d) => d.id === selected.value) || list.value[0])
const latest = computed(() => state.value.jobs.find((j) => j.device === device.value?.id))
const busy = computed(
  () => device.value?.busy || (device.value ? pending.value.has(device.value.id) : false),
)
const login = computed(() =>
  device.value
    ? 'ssh -F none -o StrictHostKeyChecking=yes -l ' + device.value.user + ' ' + device.value.ip
    : '',
)
watch(
  () => device.value?.id,
  (id) => {
    if (id) selected.value = id
    username.value = ''
    copied.value = ''
    check.value = 'system'
  },
)
watch(
  () => state.value.devices,
  (devices) => {
    if (!terminals.value.length) return
    const byId = new Map(devices.map((d) => [d.id, d]))
    const next: TerminalEntry[] = []
    for (const entry of terminals.value) {
      const current = byId.get(entry.device.id)
      if (
        current &&
        current.manual &&
        current.online &&
        current.supported &&
        current.ip === entry.device.ip &&
        current.name === entry.device.name &&
        current.user === entry.device.user
      ) {
        entry.device = current
        next.push(entry)
      }
    }
    if (next.length !== terminals.value.length) {
      terminals.value = next
      if (next.length < 2) tiled.value = false
      syncActiveTerminal()
    }
  },
)
const activeTerminalIds = computed(() => new Set(terminals.value.map((t) => t.device.id)))
const visibleTiled = computed(() => tiled.value && terminals.value.some((t) => !t.minimized))
function syncActiveTerminal() {
  if (
    activeTerminalId.value &&
    terminals.value.some((t) => t.device.id === activeTerminalId.value && !t.minimized)
  ) {
    return
  }
  let best: TerminalEntry | undefined
  for (const entry of terminals.value) {
    if (!entry.minimized && (!best || entry.z > best.z)) {
      best = entry
    }
  }
  activeTerminalId.value = best ? best.device.id : ''
}
function openTerminal(target: Device) {
  const existing = terminals.value.find((t) => t.device.id === target.id)
  if (existing) {
    existing.minimized = false
    existing.z = ++nextZ
    activeTerminalId.value = target.id
    return
  }
  terminals.value.push({
    device: target,
    session: 1,
    minimized: false,
    z: ++nextZ,
    offset: nextOffset++ % 6,
  })
  activeTerminalId.value = target.id
}
function focusTerminal(id: string) {
  const entry = terminals.value.find((t) => t.device.id === id)
  if (!entry) return
  entry.minimized = false
  entry.z = ++nextZ
  activeTerminalId.value = id
}
function toggleMinimizeTerminal(id: string) {
  const entry = terminals.value.find((t) => t.device.id === id)
  if (!entry) return
  entry.minimized = !entry.minimized
  if (!entry.minimized) {
    entry.z = ++nextZ
    activeTerminalId.value = id
  } else {
    if (activeTerminalId.value === id) activeTerminalId.value = ''
    syncActiveTerminal()
  }
}
function retryTerminal(id: string) {
  const entry = terminals.value.find((t) => t.device.id === id)
  if (!entry) return
  entry.session++
  entry.minimized = false
  entry.z = ++nextZ
  activeTerminalId.value = id
}
function closeTerminal(id: string) {
  terminals.value = terminals.value.filter((t) => t.device.id !== id)
  if (terminals.value.length < 2) tiled.value = false
  if (activeTerminalId.value === id) activeTerminalId.value = ''
  syncActiveTerminal()
  sync()
}
function toggleTiled() {
  tiled.value = !tiled.value
  if (tiled.value) {
    for (const entry of terminals.value) {
      entry.minimized = false
    }
  }
  syncActiveTerminal()
}
function resetFilter() {
  query.value = ''
  filter.value = 'all'
}
function icon(d: Device) {
  if (/server/i.test(d.name)) return Server
  if (/rk3588|jetson|raspberry/i.test(d.name)) return Cpu
  return Monitor
}
function sampleTitle(d: Device) {
  const q = d.quality
  if (!q) return
  const time = new Date(q.measuredAt).toLocaleTimeString('zh-CN', { hour12: false })
  return ['最近探测', time, q.region?.toUpperCase()]
    .filter(Boolean)
    .join(' · ')
}
function notify(e: unknown) {
  error.value = e instanceof TypeError ? '连接中断，请检查本机网关。' : String((e as Error).message)
}
let revision = 0
let polling = false
let ticks = 0
async function sync(action = 'state') {
  if (action === 'state' && (refreshing.value || polling || changing.value)) return
  const current = ++revision
  if (action === 'refresh') {
    ticks = 0
    refreshing.value = true
    error.value = ''
  } else polling = true
  try {
    const data = await api<State>(action)
    if (revision === current) {
      state.value = data
      ready.value = true
      if (error.value.startsWith('连接中断')) error.value = ''
    }
  } catch (e) {
    notify(e)
  } finally {
    if (action === 'refresh') refreshing.value = false
    else polling = false
  }
}
async function control(action: string, stream?: StreamOptions) {
  if (!device.value) return
  changing.value = true
  error.value = ''
  revision++
  try {
    state.value = await post<State>('/api', {
      action, device: device.value.id, user: props.embedded ? 'local' : username.value, stream,
    })
    username.value = ''
  } catch (e) {
    notify(e)
  } finally {
    changing.value = false
  }
}
async function run() {
  if (!device.value) return
  const id = device.value.id
  pending.value.add(id)
  error.value = ''
  try {
    await api<Job>('run', id, '', check.value)
  } catch (e) {
    notify(e)
  } finally {
    pending.value.delete(id)
    await sync()
  }
}
async function copy(key: string, content: string) {
  try {
    await navigator.clipboard.writeText(content)
    copied.value = key
    setTimeout(() => {
      copied.value = ''
    }, 1800)
  } catch {
    error.value = '复制失败，请手动选择内容。'
  }
}
let timer: number
function onVisibilityChange() {
  if (!document.hidden && !changing.value && !refreshing.value) sync('refresh')
}
onMounted(() => {
  document.addEventListener('visibilitychange', onVisibilityChange)
  sync('refresh')
  ticks = 0
  timer = window.setInterval(() => {
    if (!document.hidden && !changing.value && !refreshing.value)
      sync(++ticks % 30 ? 'state' : 'refresh')
  }, 1000)
})
onUnmounted(() => {
  clearInterval(timer)
  document.removeEventListener('visibilitychange', onVisibilityChange)
})
</script>

<template>
  <header>
    <div class="wrap bar">
      <div class="brand"><BrandMark class="brand-logo" />AI Net</div>
      <nav>
        <button :class="{ active: !historyPage }" @click="historyPage = false"><Boxes />设备管理</button>
        <button :class="{ active: historyPage }" @click="historyPage = true">
          <ListChecks />任务记录
        </button>
      </nav>
      <div class="tools">
        <span v-if="ready" class="environment live"
          ><Radio />{{ embedded ? '管理端' : '外部组网' }}</span
        >
        <slot /><button class="help-button" @click="help?.showModal()"><CircleHelp />接入说明</button>
      </div>
    </div>
  </header>
  <main class="wrap">
    <div class="heading">
      <div class="heading-copy">
        <h1>{{ historyPage ? '任务记录' : '设备管理' }}</h1>
        <span v-if="!historyPage && ready" class="summary">
          <b />{{ online }} / {{ state.devices.length }} {{ managed ? '个节点在线' : '台在线' }}
          <template v-if="directCount"><i />P2P 直连 {{ directCount }} 台</template>
          <template v-if="relayedCount"><i />中继 {{ relayedCount }} 台</template>
          <template v-if="state.jobs.length"><i />任务 {{ state.jobs.length }} 条</template>
        </span>
        <span v-else-if="historyPage" class="summary">本次会话 · {{ state.jobs.length }} 条</span>
      </div>
      <button class="outline" :disabled="refreshing || changing" @click="sync('refresh')">
        <RefreshCw :class="{ spin: refreshing }" />刷新
      </button>
      <slot name="pair" v-if="!historyPage" />
    </div>
    <div class="alert" role="alert" v-if="error || state.warning">
      {{ error || state.warning
      }}<button v-if="error" aria-label="关闭提示" @click="error = ''"><X /></button>
    </div>
    <section v-if="historyPage" class="panel log">
      <div v-if="!state.jobs.length" class="empty">
        <ListChecks />本次会话还没有任务记录<button class="link" @click="historyPage = false">
          前往设备管理
        </button>
      </div>
      <details v-for="j in state.jobs" :key="j.seq">
        <summary>
          <ChevronRight /><time>{{
            new Date(j.time).toLocaleTimeString('zh-CN', { hour12: false })
          }}</time>
          <strong>{{ j.name }}</strong><span>{{ jobLabels[j.check] || j.check }}</span
          ><span>{{ j.actor }}</span>
          <span :class="j.status">{{ statuses[j.status] }}</span>
        </summary>
        <pre>$ {{ j.command }}{{ '\n' + j.output }}</pre>
      </details>
    </section>
    <div v-else class="layout">
      <section class="panel fleet">
        <div class="filters">
          <label class="search"
            ><Search /><input
              v-model="query"
              aria-label="搜索设备"
              type="search"
              placeholder="搜索设备名称、系统或 IP"
          /></label>
          <label class="filter"
            ><select v-model="filter" aria-label="筛选在线状态">
              <option value="all">全部状态</option>
              <option value="online">在线</option>
              <option value="offline">离线</option></select
            ><ChevronDown
          /></label>
        </div>
        <div class="row labels">
          <span>设备名称</span><span class="ip-label">虚拟 IP</span><span>状态</span>
          <span class="connection"><span>连接方式</span><span>延迟</span></span>
          <span>控制权限</span>
        </div>
        <div class="rows">
          <button
            v-for="d in list"
            :key="d.id"
            class="row item"
            :aria-pressed="device?.id === d.id"
            @click="selected = d.id"
          >
            <span class="identity"
              ><span class="glyph"><component :is="icon(d)" /></span
              ><span
                ><strong :title="d.name">{{ d.name }}</strong
                ><small>{{ d.os || '未知系统' }}{{ d.desktop ? ' · 桌面通道已打开' : '' }}</small></span
              ></span
            >
            <code :title="d.ip">{{ d.ip }}</code>
            <span class="online" :class="{ offline: !d.online }"
              ><b />{{ d.online ? '在线' : '离线' }}</span
            >
            <span class="connection" :title="sampleTitle(d)">
              <span :class="d.quality?.route">{{
                !d.online ? '—' : d.quality ? routes[d.quality.route] || d.quality.route : '测量中'
              }}</span>
              <span>{{ d.online ? latency(d.quality?.rttMs) : '' }}</span>
            </span>
            <span
              class="grant"
              :class="{ waiting: !d.user, manual: d.manual, exec: d.user && !d.manual && d.level === 'exec' }"
              >{{
                !d.supported
                  ? '不支持'
                  : d.manual
                    ? '人工接管'
                    : d.user
                      ? d.level === 'exec'
                        ? '完整执行'
                        : '只读'
                      : d.revoked
                        ? '已撤销'
                        : '待授权'
              }}</span
            >
            <ChevronRight class="arrow" />
          </button>
          <div v-if="!list.length" class="empty">
            <Unplug />{{
              !ready ? '等待连接网关' : state.devices.length ? '没有匹配的设备' : managed ? '暂无可见的网络节点' : '暂无可用设备'
            }}
            <button v-if="state.devices.length" class="link" @click="resetFilter">清除筛选</button>
            <button v-else class="link" @click="help?.showModal()">查看接入说明</button>
          </div>
        </div>
      </section>
      <aside class="panel detail" v-if="device">
        <div class="title">
          <span class="glyph"><component :is="icon(device)" /></span>
          <div>
            <h2>{{ device.name }}</h2>
            <code>{{ device.user && !embedded ? device.user + '@' : '' }}{{ device.ip }}</code>
          </div>
        </div>
        <slot name="receive" :device="device" />
        <RemoteDesktop
          v-if="embedded && device.supported && device.online && device.user"
          :key="device.id"
          :device="device"
          :disabled="changing || state.devices.some(d => !!d.desktop)"
          @control="control"
        />
        <div v-if="!device.supported || !device.online" class="empty">
          <Unplug />{{ device.online ? '暂不支持该系统的检查命令' : '设备离线，暂时无法执行任务' }}
        </div>
        <template v-else-if="device.manual">
          <h3><Hand />已由你接管</h3>
          <p v-if="!device.user">
            设备曾断开连接，原会话授权已清除，自动检查仍处于暂停状态。点击下方按钮交还控制后可重新授权或恢复检查。
          </p>
          <p v-else>
            网关已暂停向这台设备派发任务。{{
              embedded
                ? '可通过远程桌面或 SSH 终端操作设备。'
                : '请在本机终端中执行下方命令，退出 SSH 后再交还控制。'
            }}
          </p>
          <button
            class="outline"
            v-if="embedded && device.user"
            :disabled="busy && !activeTerminalIds.has(device.id)"
            @click="openTerminal(device)"
          >
            <Terminal />{{ activeTerminalIds.has(device.id) ? '切换到 SSH 终端' : '打开 SSH 终端' }}
          </button>
          <div v-if="!embedded && device.user" class="output-box">
            <pre>{{ login }}</pre>
            <button @click="copy('login', login)">
              {{ copied === 'login' ? '已复制' : '复制 SSH 命令' }}
            </button>
          </div>
          <button class="primary" :disabled="changing || busy" @click="control('release')">
            交还控制
          </button>
        </template>
        <form v-else-if="!device.user" @submit.prevent="control('grant')">
          <h3><LockKeyhole />设备授权</h3>
          <p v-if="device.revoked">
            已撤销本次会话授权。在控制台重新授权前，Agent 无法恢复对该设备的只读检查。
          </p>
          <p v-else-if="embedded">
            设备端默认开放受控能力，由管理端统一决定权限边界：可授予只读检查（状态巡检与文件读取），或授予完整执行权限（命令执行、文件写入与端口透传）。
          </p>
          <p v-else>允许控制台和已接入的 Agent 在本次会话中检查系统信息、运行时间和磁盘用量。</p>
          <label v-if="!embedded"
            >SSH 用户名<input
              v-model.trim="username"
              required
              maxlength="63"
              pattern="[a-zA-Z_][a-zA-Z0-9_.\-]{0,62}"
              placeholder="远端已有的账户名"
          /></label>
          <div v-if="embedded" class="actions">
            <button class="primary" type="submit" :disabled="changing">
              <ShieldCheck />授权只读
            </button>
            <button class="outline" type="button" :disabled="changing" @click="control('grant-exec')">
              <Terminal />授权完整执行
            </button>
          </div>
          <button v-else class="primary" :disabled="changing || !username">
            <ShieldCheck />授权只读检查
          </button>
        </form>
        <template v-else>
          <div v-if="embedded" class="perm-switch">
            <span class="perm-label">Agent 权限</span>
            <div class="perm-seg" role="group" aria-label="Agent 权限等级">
              <button
                type="button"
                :aria-pressed="device.level !== 'exec'"
                :disabled="changing"
                @click="device.level === 'exec' && control('grant-readonly')"
              >
                只读（检查 / 读文件）
              </button>
              <button
                type="button"
                :aria-pressed="device.level === 'exec'"
                :disabled="changing"
                @click="device.level !== 'exec' && control('grant-exec')"
              >
                完整执行（命令 / 写 / 透传）
              </button>
            </div>
          </div>
          <h3><Activity />只读检查</h3>
          <div class="checks">
            <button
              v-for="(label, key) in checks"
              :key="key"
              :aria-pressed="key === check"
              @click="check = key"
            >
              <component :is="icons[key]" />{{ label }}
            </button>
          </div>
          <div class="actions">
            <button class="primary" :disabled="busy || changing" @click="run">
              <LoaderCircle v-if="busy" class="spin" /><Play v-else />{{ busy ? '执行中' : '执行检查' }}
            </button>
            <button class="outline" :disabled="changing" @click="control('manual')">
              <Hand />人工接管
            </button>
          </div>
          <div class="output-box" aria-live="polite">
            <div class="term-bar">
              <span class="mac-dots" aria-hidden="true"><i /><i /><i /></span>
              <Terminal />{{ embedded ? '设备输出' : 'SSH 输出' }}
              <button v-if="latest?.output" aria-label="复制输出" @click="copy('result', latest.output)">
                <Check v-if="copied === 'result'" /><Copy v-else />
              </button>
            </div>
            <pre v-if="busy">正在执行检查…</pre>
            <template v-else-if="latest">
              <pre
                >{{ embedded ? jobLabels[latest.check] || latest.check : '$ ' + latest.command
                }}{{ '\n' + latest.output }}</pre>
              <small :class="latest.status"
                >{{ statuses[latest.status] }} · {{ latest.actor }}</small
              ></template
            >
            <pre v-else class="muted">等待执行检查…</pre>
          </div>
        </template>
        <div v-if="device.user" class="foot">
          <span
            ><ShieldCheck />{{
              embedded
                ? device.level === 'exec'
                  ? '本次会话：完整执行权限'
                  : '本次会话：只读权限'
                : '本次会话已授权'
            }}</span
          ><button :disabled="changing" @click="control('revoke')">撤销授权</button>
        </div>
        <button class="unpair" v-if="embedded && !managed" @click="$emit('forget', device)">解除配对</button>
      </aside>
    </div>
  </main>
  <div v-if="embedded && terminals.length" class="term-workspace" :class="{ tiled: visibleTiled }">
    <ShellTerminal
      v-for="entry in terminals"
      :key="entry.device.id + ':' + entry.session"
      :device="entry.device"
      :z-index="entry.z"
      :active="!props.hidden && activeTerminalId === entry.device.id && !entry.minimized"
      :minimized="entry.minimized"
      :hidden="!!props.hidden"
      :tiled="visibleTiled"
      :offset="entry.offset"
      @focus="focusTerminal(entry.device.id)"
      @minimize="toggleMinimizeTerminal(entry.device.id)"
      @retry="retryTerminal(entry.device.id)"
      @close="closeTerminal(entry.device.id)"
    />
  </div>
  <div v-if="embedded && terminals.length" class="term-dock" role="region" aria-label="已打开的 SSH 终端">
    <button
      v-for="entry in terminals"
      :key="entry.device.id"
      class="term-dock-item"
      :class="{ minimized: entry.minimized, active: activeTerminalId === entry.device.id && !entry.minimized }"
      @click="
        entry.minimized || activeTerminalId !== entry.device.id
          ? focusTerminal(entry.device.id)
          : toggleMinimizeTerminal(entry.device.id)
      "
    >
      <b />
      <Terminal />
      <span>{{ entry.device.name }}</span>
    </button>
    <button v-if="terminals.length >= 2" class="term-dock-tile" :class="{ active: visibleTiled }" @click="toggleTiled">
      <LayoutGrid />{{ visibleTiled ? '浮动窗口' : '并排平铺' }}
    </button>
  </div>
  <dialog ref="help" aria-label="接入说明">
    <div class="title">
      <h2>接入说明</h2>
      <button aria-label="关闭" @click="help?.close()"><X /></button>
    </div>
    <h3>{{ managed ? '接入设备' : '配对设备' }}</h3>
    <p v-if="managed">
      这里列出 Headscale 可见的非管理节点。在线仅表示组网在线，设备需运行 AI Net 设备端才能接受检查或转发 SSH。
    </p>
    <p v-else>
      在管理端生成配对码，在设备端输入。配对后在管理端选择设备，授权本次只读检查。可直接连接远程桌面，Agent 会继续工作。如需暂停 Agent 或使用 SSH 终端，点「人工接管」。
    </p>
    <h3>Agent 调用</h3>
    <p>
      启动时会自动在本机私有配置中生成只读 Agent 会话令牌，也可用 <code>ainet -agents</code>
      打印并通过 <code>AINET_AGENT_TOKEN</code> 传入。内置管理端默认允许首次只读巡检；一旦在控制台「人工接管」或「撤销授权」，Agent
      将被立即阻止且无法自行恢复，直到控制台「交还控制」或重新授权。已发出的远端命令可能仍会完成。
    </p>
  </dialog>
</template>
