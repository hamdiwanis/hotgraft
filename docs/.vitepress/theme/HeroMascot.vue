<script setup lang="ts">
import { withBase } from 'vitepress'

// Embers drift up from the flame: [left %, delay s, duration s, size px].
const embers = [
  [38, 0, 3.6, 6], [52, 1.1, 4.2, 4], [61, 2.3, 3.4, 5], [46, 0.7, 4.6, 3],
  [57, 3.0, 3.9, 6], [42, 1.9, 4.4, 4], [66, 0.4, 3.7, 3], [50, 2.7, 4.0, 5],
]
</script>

<template>
  <div class="hero-mascot">
    <div class="glow" />
    <span
      v-for="(e, i) in embers"
      :key="i"
      class="ember"
      :style="{ left: e[0] + '%', animationDelay: e[1] + 's', animationDuration: e[2] + 's', width: e[3] + 'px', height: e[3] + 'px' }"
    />
    <img :src="withBase('/mascot.svg')" alt="hotgraft mascot" />
  </div>
</template>

<style scoped>
.hero-mascot {
  position: relative;
  width: 240px;
  height: 240px;
}
@media (min-width: 960px) {
  .hero-mascot { width: 330px; height: 330px; }
}
img {
  position: relative;
  width: 100%;
  height: 100%;
  animation: float 6s ease-in-out infinite;
  filter: drop-shadow(0 18px 30px rgba(255, 98, 0, 0.35));
}
.glow {
  position: absolute;
  inset: 8%;
  border-radius: 50%;
  background: radial-gradient(circle, rgba(255, 121, 0, 0.55), rgba(255, 170, 40, 0.15) 55%, transparent 70%);
  filter: blur(40px);
  animation: pulse 3.2s ease-in-out infinite;
}
.ember {
  position: absolute;
  bottom: 52%;
  border-radius: 50%;
  background: radial-gradient(circle, #ffd27a, #ff7900 60%, transparent 70%);
  opacity: 0;
  animation-name: rise;
  animation-timing-function: ease-out;
  animation-iteration-count: infinite;
  z-index: 1;
}
@keyframes float {
  0%, 100% { transform: translateY(0) rotate(0deg); }
  50% { transform: translateY(-12px) rotate(-1.5deg); }
}
@keyframes pulse {
  0%, 100% { opacity: 0.75; transform: scale(1); }
  50% { opacity: 1; transform: scale(1.08); }
}
@keyframes rise {
  0% { opacity: 0; transform: translate(0, 0) scale(1); }
  15% { opacity: 1; }
  100% { opacity: 0; transform: translate(14px, -170px) scale(0.3); }
}
@media (prefers-reduced-motion: reduce) {
  img, .glow, .ember { animation: none; }
  .ember { display: none; }
}
</style>
