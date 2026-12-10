// The sky: the color above you at each hour.
const SKY = [ // [hour, r, g, b]
  [0, 52, 58, 138], [4.5, 78, 72, 168], [6, 178, 112, 178], [7, 244, 150, 150], [8.3, 248, 202, 150], [9.3, 196, 192, 232],
  [10.5, 140, 206, 240], [14, 108, 184, 242], [16.5, 150, 190, 236], [18, 250, 186, 110], [19.2, 240, 120, 110],
  [20.5, 170, 84, 160], [22, 88, 74, 170], [24, 52, 58, 138],
];

export function sky(unix) {
  const d = new Date(unix * 1000);
  const hour = d.getHours() + d.getMinutes() / 60;
  const i = SKY.findIndex(([h]) => h > hour);
  const [a, b] = [SKY[i - 1], SKY[i]];
  const mix = (hour - a[0]) / (b[0] - a[0]);
  return `rgb(${[1, 2, 3].map((c) => Math.round(a[c] + (b[c] - a[c]) * mix)).join(" ")})`;
}

export function setSky(unix) {
  const style = document.documentElement.style;
  style.setProperty("--sky", sky(unix));
  style.setProperty("--sky-later", sky(unix + 3 * 3600));
}
