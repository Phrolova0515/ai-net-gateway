<script setup lang="ts">
import { computed, reactive } from 'vue'
import { Monitor, Unplug, Link2 } from '@lucide/vue'
import type { Device, StreamOptions } from './api'

const props = defineProps<{ device: Device; disabled: boolean; reverse?: boolean }>()
const emit = defineEmits<{ control: [action: string, stream?: StreamOptions] }>()
const key = 'desktop-settings:' + props.device.id
const stream = reactive<StreamOptions>({
  adaptive: true, lowLatency: true, systemKeys: 'inherit',
  height: 1440, bitrate: 70, codec: 'auto', yuv444: true, native: false, stats: false,
})
const health = computed(() => props.device.desktopHealth)
const resolution = computed({
  get: () => stream.native ? 'native' : String(stream.height),
  set(value: string) {
    stream.native = value === 'native'
    if (!stream.native) stream.height = Number(value)
  },
})
const relayed = computed(() => ['derp', 'peer-relay'].includes(props.device.quality?.route || ''))
try {
  const saved = JSON.parse(localStorage.getItem(key) || 'null')
  if (
    saved &&
    [1080, 1440].includes(saved.height) &&
    Number.isInteger(saved.bitrate) &&
    saved.bitrate >= 10 &&
    saved.bitrate <= 500 &&
    ['auto', 'H.264', 'HEVC'].includes(saved.codec)
  ) {
    stream.height = saved.height
    stream.bitrate = saved.bitrate
    stream.codec = saved.codec
    // v1 stored false even when the user had never touched the checkbox.
    stream.yuv444 = saved.version !== 2 || saved.yuv444 !== false
    stream.native = saved.native === true
    stream.stats = saved.stats === true
    stream.adaptive = saved.adaptive !== false
    stream.lowLatency = saved.lowLatency !== false
    if (['inherit', 'fullscreen', 'never'].includes(saved.systemKeys)) stream.systemKeys = saved.systemKeys
  }
} catch {
  // The embedded view can disable persistent storage.
}
function start() {
  try {
    localStorage.setItem(key, JSON.stringify({ ...stream, version: 2 }))
  } catch {
    /* session only */
  }
  emit('control', 'desktop-start', { ...stream, relay: relayed.value })
}
</script>

<template>
  <section class="remote">
    <h3><Monitor />远程桌面 <small>Moonlight · 60 FPS</small></h3>
    <template v-if="device.desktop">
      <p v-if="device.desktop === 'desktop-pair'">
        请在被控电脑的 Sunshine PIN 页面输入 Moonlight 显示的配对码。完成后关闭配对窗口，再连接桌面。
      </p>
      <p v-else>桌面通道已打开。{{ device.manual ? '人工接管中，交还控制即可恢复 Agent。' : 'Agent 可按当前权限继续工作。' }}</p>
      <template v-if="device.desktop === 'desktop-start'">
        <div v-if="health" class="metrics" aria-label="串流状态">
          <span>目标码率<strong>{{ health.rate }} Mbps</strong></span>
          <span>视频接收<strong>{{ health.videoMbps.toFixed(1) }} Mbps</strong></span>
          <span>往返延迟<strong>{{ health.rtt < 0 ? '—' : health.rtt + ' ms' }}</strong></span>
          <span>累计视频丢包<strong>{{ health.sequenced ? health.lost : '—' }}</strong></span>
        </div>
        <p v-if="health?.unstable" role="status">链路波动，当前连接会保持。请先完成拖拽或组合键操作。</p>
        <p v-if="health && health.next < health.rate">建议下次连接开启自动码率，降至 {{ health.next }} Mbps 或更低。</p>
        <p>串流中按 Ctrl + Alt + Shift + C 切换本地光标，按 Ctrl + Alt + Shift + K 切换系统快捷键捕获。</p>
      </template>
      <button class="outline" @click="emit('control', 'desktop-stop')">
        <Unplug />断开桌面通道
      </button>
    </template>
    <template v-else>
      <p v-if="device.desktopError" role="alert">{{ device.desktopError }}</p>

      <div class="options">
        <label
          >分辨率
          <select v-model="resolution">
            <option value="native">原生 1:1 · 主屏</option>
            <option value="1080">1920 × 1080</option>
            <option value="1440">2560 × 1440</option>
          </select>
        </label>
        <label
          >编码
          <select v-model="stream.codec">
            <option value="auto">自动</option>
            <option value="HEVC">H.265</option>
            <option value="H.264">H.264</option>
          </select>
        </label>
      </div>
      <p class="native-note" v-if="stream.native">
        按主屏像素尺寸无边框全屏显示。两端分辨率需一致，请让 Sunshine 捕获主屏。
      </p>
      <label class="rate">
        {{ stream.adaptive ? '码率上限' : '目标码率' }} <strong>{{ stream.bitrate }} Mbps</strong>
        <input v-model.number="stream.bitrate" type="range" min="10" max="500" step="5"
          :aria-valuetext="stream.bitrate + ' Mbps'" />
      </label>
      <div class="rates" role="group" aria-label="快捷码率（Mbps）">
        <button v-for="rate in [20, 50, 100, 150, 200, 500]" :key="rate" type="button"
          :aria-pressed="stream.bitrate === rate" @click="stream.bitrate = rate">
          {{ rate }}
        </button>
      </div>
      <label class="checkline">
        <input v-model="stream.adaptive" type="checkbox" />连接时自动选择码率
      </label>
      <p v-if="stream.adaptive" class="native-note">根据往返延迟、抖动和近期丢包选档。1080p 最高 60 Mbps，更高分辨率最高 90 Mbps。关闭后使用指定码率。</p>
      <p v-else-if="relayed">当前经过中继，建议从 20 Mbps 起试，卡顿时降低码率。</p>
      <p v-else-if="stream.bitrate > 150">高码率需要稳定的高速直连。出现丢帧或延迟时，请降低码率。</p>
      <label class="checkline">
        <input v-model="stream.yuv444" type="checkbox" />4:4:4 文字增强（需两端支持）
      </label>
      <label class="checkline">
        <input v-model="stream.stats" type="checkbox" />显示 Moonlight 性能统计
      </label>
      <label class="checkline">
        <input v-model="stream.lowLatency" type="checkbox" />低延迟显示（关闭垂直同步，可能撕裂）
      </label>
      <label class="keys">系统快捷键
        <select v-model="stream.systemKeys">
          <option value="inherit">沿用 Moonlight 设置</option>
          <option value="fullscreen">仅全屏时发送到远端</option>
          <option value="never">保留在本机</option>
        </select>
      </label>
      <p>鼠标按绝对坐标定位。Ctrl + Alt + Shift + C 可切换本地光标，若出现双光标再按一次。部分系统快捷键由操作系统保留。</p>
      <div class="actions">
        <button class="outline" :disabled="disabled" @click="emit('control', 'desktop-pair')">
          <Link2 />首次配对
        </button>
        <button class="primary" :disabled="disabled" @click="start"><Monitor />连接桌面</button>
      </div>
      <p v-if="reverse">请先让管理端允许本机连接。桌面连接不会改变 Agent 权限。</p>
      <p v-else>
        连接桌面不改变 Agent 权限。需要暂停 Agent 时，点「人工接管」。
      </p>
    </template>
  </section>
</template>

<style scoped>
.remote {
  border-bottom: 1px solid var(--edge-subtle);
  margin: 12px 0 16px;
  padding-bottom: 16px;
}
small,
strong {
  margin-left: auto;
  font-weight: 500;
}
small,
label {
  font-size: 12.5px;
  color: var(--dim);
}
.metrics {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
  padding: 12px;
  margin-top: 12px;
  background: var(--input-bg);
  border-radius: 8px;
  font-size: 12px;
  color: var(--dim);
}
.metrics strong { display: block; margin: 3px 0 0; color: var(--blue); }
.keys { display: block; font-size: 12px; color: var(--dim); }
.options {
  display: grid;
  grid-template-columns: 1.35fr 1fr;
  gap: 12px;
  margin: 15px 0;
}
select {
  display: block;
  width: 100%;
  margin-top: 5px;
  padding: 0 6px;
  appearance: auto;
  height: 34px;
  color: var(--ink);
  background: var(--input-bg);
  border: 1px solid var(--edge-subtle);
}
.rate,
.checkline {
  display: flex;
  gap: 6px;
  flex-wrap: wrap;
  align-items: center;
}
.rate input {
  flex-basis: 100%;
  width: 100%;
  accent-color: var(--blue);
}
.rate strong { color: var(--ink); font-variant-numeric: tabular-nums; }
.rates {
  display: grid;
  grid-template-columns: repeat(6, minmax(0, 1fr));
  gap: 4px;
  margin: 5px 0 10px;
}
.rates button {
  padding: 4px 0;
  min-width: 0;
  font-size: 12px;
  border: 1px solid var(--edge-subtle);
  border-radius: 7px;
  background: var(--input-bg);
  color: var(--dim);
}
.rates button:hover, .rates button[aria-pressed='true'] {
  color: var(--blue);
  border-color: currentColor;
}
.remote .native-note { margin: -4px 0 12px; }
.checkline {
  margin: 12px 0 15px;
  cursor: pointer;
}
.remote p {
  font-size: 12px;
  margin: 10px 0 0;
}
.remote p[role='alert'] {
  color: var(--red);
}
.remote > button {
  margin-top: 12px;
  width: 100%;
}
</style>
