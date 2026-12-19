<script setup lang="ts">
// The mascot drawn inline so its head can burn: two copies of the flame
// shape, distorted by animated noise, flicker behind it like tongues of fire,
// and the head itself sways from its base.
import raw from '../../public/mascot.svg?raw'

const path = (id: string) => raw.match(new RegExp(`id="${id}"[^>]* d="([^"]+)"`))![1]
const head = path('mascot')
const face = path('face')
const place = 'translate(30 30) scale(1.15)'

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
    <svg class="flame" viewBox="-12 -40 466 524" role="img" aria-label="hotgraft mascot">
      <defs>
        <filter id="hg-fire-a" x="-20%" y="-30%" width="140%" height="150%">
          <feTurbulence type="fractalNoise" baseFrequency="0.018 0.045" numOctaves="2" seed="4" result="n">
            <animate attributeName="baseFrequency" dur="2.6s" repeatCount="indefinite"
              values="0.018 0.045; 0.022 0.06; 0.016 0.05; 0.018 0.045" />
          </feTurbulence>
          <feDisplacementMap in="SourceGraphic" in2="n" scale="26" xChannelSelector="R" yChannelSelector="G" />
          <feGaussianBlur stdDeviation="2.5" />
        </filter>
        <filter id="hg-fire-b" x="-20%" y="-30%" width="140%" height="150%">
          <feTurbulence type="fractalNoise" baseFrequency="0.024 0.07" numOctaves="2" seed="9" result="n">
            <animate attributeName="baseFrequency" dur="1.9s" repeatCount="indefinite"
              values="0.024 0.07; 0.02 0.055; 0.028 0.08; 0.024 0.07" />
          </feTurbulence>
          <feDisplacementMap in="SourceGraphic" in2="n" scale="16" xChannelSelector="R" yChannelSelector="G" />
          <feGaussianBlur stdDeviation="1.2" />
        </filter>
      </defs>
      <g class="tongue outer" filter="url(#hg-fire-a)">
        <path :d="head" :transform="place" fill="#FFB020" />
      </g>
      <g class="tongue inner" filter="url(#hg-fire-b)">
        <path :d="head" :transform="place" fill="#FF5A00" />
      </g>
      <g class="head">
        <path :d="face" :transform="place" fill="#FFFFFF" />
        <path :d="head" :transform="place" fill="#FF7900" fill-rule="evenodd" />
      </g>
    </svg>
  </div>
</template>

<style scoped>
.hero-mascot {
  position: relative;
  width: 240px;
  height: 270px;
}
@media (min-width: 960px) {
  .hero-mascot { width: 330px; height: 370px; }
}
.flame {
  position: relative;
  width: 100%;
  height: 100%;
  overflow: visible;
  animation: float 6s ease-in-out infinite;
  filter: drop-shadow(0 18px 30px rgba(255, 98, 0, 0.35));
}
.flame g {
  transform-box: fill-box;
  transform-origin: 50% 100%;
}
.head { animation: sway 2.4s ease-in-out infinite; }
.tongue.outer { opacity: 0.6; animation: lick-a 1.3s ease-in-out infinite; }
.tongue.inner { opacity: 0.85; animation: lick-b 0.9s ease-in-out infinite; }

.glow {
  position: absolute;
  inset: 12% 8% 4%;
  border-radius: 50%;
  background: radial-gradient(circle, rgba(255, 121, 0, 0.55), rgba(255, 170, 40, 0.15) 55%, transparent 70%);
  filter: blur(40px);
  animation: pulse 1.6s ease-in-out infinite;
}
.ember {
  position: absolute;
  bottom: 55%;
  border-radius: 50%;
  background: radial-gradient(circle, #ffd27a, #ff7900 60%, transparent 70%);
  opacity: 0;
  animation-name: rise;
  animation-timing-function: ease-out;
  animation-iteration-count: infinite;
  z-index: 1;
}

@keyframes float {
  0%, 100% { transform: translateY(0); }
  50% { transform: translateY(-10px); }
}
@keyframes sway {
  0%, 100% { transform: skewX(0deg) scale(1, 1); }
  25% { transform: skewX(-1.6deg) scale(0.995, 1.015); }
  50% { transform: skewX(0.8deg) scale(1.005, 0.995); }
  75% { transform: skewX(1.6deg) scale(0.995, 1.02); }
}
@keyframes lick-a {
  0%, 100% { transform: scale(1.07, 1.1) skewX(0deg); }
  30% { transform: scale(1.05, 1.17) skewX(-3deg); }
  60% { transform: scale(1.09, 1.08) skewX(2deg); }
  80% { transform: scale(1.06, 1.15) skewX(3deg); }
}
@keyframes lick-b {
  0%, 100% { transform: scale(1.03, 1.05) skewX(1deg); }
  40% { transform: scale(1.02, 1.1) skewX(-2deg); }
  70% { transform: scale(1.04, 1.04) skewX(2deg); }
}
@keyframes pulse {
  0%, 100% { opacity: 0.75; transform: scale(1); }
  40% { opacity: 1; transform: scale(1.07); }
  70% { opacity: 0.85; transform: scale(1.02); }
}
@keyframes rise {
  0% { opacity: 0; transform: translate(0, 0) scale(1); }
  15% { opacity: 1; }
  100% { opacity: 0; transform: translate(14px, -170px) scale(0.3); }
}
@media (prefers-reduced-motion: reduce) {
  .flame, .flame g, .glow { animation: none; }
  .tongue, .ember { display: none; }
}
</style>
