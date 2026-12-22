<script setup lang="ts">
import { useId } from 'vue'
const gid = 'ainet-brand-' + useId()
</script>

<template>
  <svg viewBox="0 0 64 64" class="brand-mark" aria-hidden="true" xmlns="http://www.w3.org/2000/svg">
    <defs>
      <linearGradient :id="gid" x1="0" y1="0" x2="0.8" y2="1">
        <stop offset="0%" stop-color="#1d90ff" />
        <stop offset="100%" stop-color="#0062d6" />
      </linearGradient>
    </defs>
    <rect x="2" y="2" width="60" height="60" rx="15" :fill="'url(#' + gid + ')'" />
    <rect
      x="2.75"
      y="2.75"
      width="58.5"
      height="58.5"
      rx="14.25"
      fill="none"
      stroke="rgba(255,255,255,0.24)"
      stroke-width="1.5"
    />
    <g transform="rotate(-35 32 32)">
      <rect x="14" y="23" width="22" height="18" rx="9" fill="none" stroke="#ffffff" stroke-width="4.8" />
      <rect x="28" y="23" width="22" height="18" rx="9" fill="none" stroke="#7ce8ff" stroke-width="4.8" />
    </g>
  </svg>
</template>
