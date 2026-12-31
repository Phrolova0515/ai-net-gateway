<script setup lang="ts">
import { reactive } from 'vue'
import { Monitor, Unplug, Link2 } from '@lucide/vue'
import type { Device, StreamOptions } from './api'

const props = defineProps<{ device: Device; disabled: boolean; reverse?: boolean }>()
const emit = defineEmits<{ control: [action: string, stream?: StreamOptions] }>()
const key = 'desktop-settings:' + props.device.id
const stream = reactive<StreamOptions>({ height: 1440, bitrate: 35, codec: 'auto', yuv444: false })
try {
  const saved = JSON.parse(localStorage.getItem(key) || 'null')
  if (
    saved &&
    [1080, 1440].includes(saved.height) &&
    Number.isInteger(saved.bitrate) &&
    saved.bitrate >= 10 &&
    saved.bitrate <= 100 &&
    ['auto', 'H.264', 'HEVC'].includes(saved.codec)
  ) {
    stream.height = saved.height
    stream.bitrate = saved.bitrate
    stream.codec = saved.codec
    stream.yuv444 = !!saved.yuv444
  }
} catch {
  // The embedded view can disable persistent storage.
}
function start() {
  try {
    localStorage.setItem(key, JSON.stringify(stream))
  } catch {
    /* session only */
  }
  emit('control', 'desktop-start', stream)
}
</script>

<template>
  <section class="remote">
    <h3><Monitor />远程桌面 <small>Moonlight · 60 FPS</small></h3>
    <template v-if="device.desktop">
      <p v-if="device.desktop === 'desktop-pair'">
        请在被控电脑的 Sunshine 的 PIN 页面输入 Moonlight 显示的配对码。完成后关闭配对窗口，再连接桌面。
      </p>
      <p v-else>桌面通道已打开。{{ device.manual ? '人工接管中，交还控制即可恢复 Agent。' : 'Agent 可按当前权限继续工作。' }}</p>
      <button class="outline" @click="emit('control', 'desktop-stop')">
        <Unplug />断开桌面通道
      </button>
    </template>
    <template v-else>
      <p v-if="device.desktopError" role="alert">{{ device.desktopError }}</p>
      <p v-if="device.quality?.route === 'derp' || device.quality?.route === 'peer-relay'">
        当前经过中继。若画面卡顿，可先选 1080p 并降低码率。
      </p>
      <div class="options">
        <label
          >分辨率
          <select
            v-model.number="stream.height"
            @change="stream.bitrate = stream.height === 1440 ? 35 : 20"
          >
            <option :value="1080">1920 × 1080</option>
            <option :value="1440">2560 × 1440</option>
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
      <label class="rate"
        >码率 <strong>{{ stream.bitrate }} Mbps</strong>
        <input v-model.number="stream.bitrate" type="range" min="10" max="100" step="5" />
      </label>
      <label class="checkline"
        ><input v-model="stream.yuv444" type="checkbox" />4:4:4 文字增强（需两端支持）</label
      >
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
  accent-color: var(--blue);
}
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
