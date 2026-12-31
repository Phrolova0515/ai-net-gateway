<script setup lang="ts">
import { ref } from 'vue'

// Receivers only. No global event hooks, keystroke history, storage or network.
const panel = ref<HTMLDialogElement>()
const keys = ['Control', 'Shift', 'Alt', 'Meta', 'ArrowLeft', 'ArrowRight', 'ArrowUp', 'ArrowDown']
const held = ref(new Set<string>())
const corners = ref(new Set<number>())
const buttons = ref(0)
const drag = ref('')
const wheel = ref('')
let start = -1

function key(e: KeyboardEvent) {
  if (!keys.includes(e.key)) return
  e.preventDefault()
  if (e.type === 'keydown') held.value.add(e.key)
  else held.value.delete(e.key)
}
function release() {
  held.value.clear()
  buttons.value = 0
  start = -1
}
function reset() {
  release()
  drag.value = wheel.value = ''
  corners.value.clear()
}
function pointer(e: PointerEvent) {
  const box = e.currentTarget as HTMLElement
  const rect = box.getBoundingClientRect()
  const x = e.clientX - rect.left
  const y = e.clientY - rect.top
  const targets = [[24, 24], [rect.width - 24, 24], [24, rect.height - 24], [rect.width - 24, rect.height - 24]]
  const hit = targets.findIndex(([a, b]) => Math.hypot(x - a, y - b) <= 15)
  buttons.value = e.buttons
  if (e.type === 'pointerdown') {
    box.focus()
    box.setPointerCapture(e.pointerId)
    start = e.button === 0 ? hit : -1
  } else if (e.type === 'pointerup') {
    if (start >= 0 && hit === start) corners.value.add(hit)
    if (start >= 0 && hit !== start) {
      drag.value = Math.hypot(x - rect.width / 2, y - rect.height / 2) <= 22 ? '拖放成功' : '未在中心松开'
    }
    start = -1
  }
}
</script>

<template>
  <button class="link" @click="panel?.showModal()">键鼠自检</button>
  <Teleport to="body">
    <dialog ref="panel" aria-label="键鼠自检" @close="reset">
      <h3>键鼠自检</h3>
      <p>依次点击四个圆点，再从任一点拖到中心松开。在测试区滚动，按住 Ctrl + Shift + 方向键后逐个松开，检查高亮是否同步消失。</p>
      <div class="pad" tabindex="0" aria-label="键鼠测试区" @contextmenu.prevent
        @pointerdown="pointer" @pointerup="pointer" @pointercancel="release" @blur="release"
        @pointermove="buttons = $event.buttons"
        @wheel.prevent="wheel = $event.deltaY < 0 ? '上滚' : '下滚'"
        @keydown="key" @keyup="key">
        <i v-for="n in 4" :key="n" :class="{ on: corners.has(n - 1) }">{{ n }}</i>
        <strong>＋</strong>
      </div>
      <p>命中 {{ corners.size }}/4　{{ drag || '等待拖放' }}　{{ wheel }}</p>
      <div class="indicators">
        <span v-for="(label, i) in ['左键', '右键', '中键']" :key="label" :class="{ on: buttons & (1 << i) }">{{ label }}</span>
        <span v-for="k in keys" :key="k" :class="{ on: held.has(k) }">{{ k.replace('Arrow', '') }}</span>
      </div>
      <p>仅在测试区显示上述按键状态，不保存或上传。失焦会重置按下状态。</p>
      <div class="actions">
        <button class="outline" @click="reset">重测</button>
        <button class="primary" @click="panel?.close()">完成</button>
      </div>
    </dialog>
  </Teleport>
</template>

<style scoped>
dialog { width: min(510px, 94vw); }
.pad {
  background: var(--input-bg);
  position: relative;
  height: clamp(120px, 26vh, 240px);
  border-radius: 12px;
  user-select: none;
  touch-action: none;
  cursor: crosshair;
}
.pad:focus { outline: 2px solid var(--blue); }
.pad i, .pad strong {
  position: absolute;
  display: grid;
  place-items: center;
  width: 30px;
  height: 30px;
  border-radius: 50%;
  box-shadow: inset 0 0 0 1px var(--blue);
  font-style: normal;
  color: var(--blue);
}
.pad i:nth-child(odd) { left: 9px; }
.pad i:nth-child(even) { right: 9px; }
.pad i:nth-child(-n+2) { top: 9px; }
.pad i:nth-child(n+3) { bottom: 9px; }
.pad strong { inset: 0; margin: auto; width: 44px; height: 44px; }
.indicators { display: flex; flex-wrap: wrap; gap: 6px; }
.indicators span { padding: 4px 8px; background: var(--input-bg); border-radius: 6px; font-size: 12px; }
.pad i.on, .indicators span.on { background: var(--green); color: white; box-shadow: none; }
</style>
