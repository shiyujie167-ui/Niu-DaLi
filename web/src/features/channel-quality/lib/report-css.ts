/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
/** Styles of the exported report, which stands alone without the app's theme. */
export const REPORT_CSS = `
:root{color-scheme:light dark;--bg:#f5f6f8;--card:#fff;--text:#161a20;--muted:#646e7b;--line:#e2e5ea}
@media (prefers-color-scheme:dark){:root{--bg:#0e1116;--card:#161b22;--text:#e8ebef;--muted:#939daa;--line:#262d37}}
@media print{:root{color-scheme:light;--bg:#fff;--card:#fff;--text:#161a20;--muted:#646e7b;--line:#d8dce2}details{display:none}.card,.tile,.hero{break-inside:avoid}}
*{box-sizing:border-box}
body{margin:0 auto;max-width:1080px;padding:32px 20px;background:var(--bg);color:var(--text);font:14px/1.6 system-ui,-apple-system,"PingFang SC","Microsoft YaHei",sans-serif;-webkit-print-color-adjust:exact;print-color-adjust:exact}
.hero,.card,.tile{background:var(--card);border:1px solid var(--line);border-radius:12px}
.hero{display:flex;gap:24px;align-items:center;justify-content:space-between;padding:24px;border-top:3px solid var(--tone)}
.hero h1{margin:10px 0 4px;font-size:26px;line-height:1.25}
.hero p{margin:0 0 10px;color:var(--muted)}
.pill,.chip{display:inline-block;border-radius:99px;font-size:12px}
.pill{padding:2px 10px;color:var(--tone);border:1px solid var(--tone);font-weight:600}
.chip{margin:0 6px 6px 0;padding:1px 8px;border:1px solid var(--line);color:var(--muted)}
.score{flex:none;font-size:64px;font-weight:700;line-height:1;color:var(--tone);font-variant-numeric:tabular-nums}
.score small{margin-left:6px;font-size:14px;font-weight:400;color:var(--muted)}
.grid{display:grid;gap:12px;margin-top:12px}
.four{grid-template-columns:repeat(auto-fit,minmax(200px,1fr))}
.six{grid-template-columns:repeat(auto-fit,minmax(140px,1fr))}
.two{grid-template-columns:repeat(auto-fit,minmax(min(320px,100%),1fr))}
.tile{padding:10px 14px}
.tile span{display:block;font-size:12px;color:var(--muted)}
.tile b{font-size:17px;font-variant-numeric:tabular-nums}
.tile b.tone{color:var(--tone)}
.card{padding:16px 18px}
body>.card{margin-top:12px}
h2{margin:0 0 8px;font-size:15px}
ul{margin:0;padding:0;list-style:none}
li{padding:8px 0;border-top:1px solid var(--line)}
.row{display:flex;align-items:center;gap:8px}
.dot{display:inline-block;flex:none;width:8px;height:8px;border-radius:3px;background:var(--tone)}
.row strong{flex:1;font-weight:600}
em{font-style:normal;font-size:12px;color:var(--tone)}
li p{margin:2px 0 0 16px;font-size:12.5px;color:var(--muted);overflow-wrap:anywhere}
details{margin:6px 0 0 16px;font-size:12px}
summary{cursor:pointer;color:var(--muted)}
pre{max-height:360px;overflow:auto;padding:10px;border-radius:8px;background:var(--bg);white-space:pre-wrap;overflow-wrap:anywhere}
table{width:100%;border-collapse:collapse;font-variant-numeric:tabular-nums}
td,th{padding:6px 8px;border-top:1px solid var(--line);overflow-wrap:anywhere;text-align:start;vertical-align:top}
th{font-size:12px;font-weight:400;color:var(--muted)}
td:first-child{width:24px}
figure{margin:0;overflow:hidden;border:1px solid var(--line);border-radius:8px;break-inside:avoid}
figure img{display:block;width:100%;aspect-ratio:4/3;object-fit:contain;background:#fff}
figcaption{padding:6px 10px;font-size:12px;color:var(--muted)}
`
