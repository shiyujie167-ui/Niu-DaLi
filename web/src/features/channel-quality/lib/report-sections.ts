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
import type { TFunction } from 'i18next'

import {
  FORGERY_META,
  SIGNATURE_META,
  STATE_META,
  type Tone,
} from '../constants'
import type {
  Forgery,
  IQItem,
  ModelResult,
  Pelican,
  QualityState,
  SignatureSample,
} from '../types'
import { svgImageUrl } from './svg'

export const TONE_COLORS: Record<Tone, string> = {
  success: '#16a37b',
  warning: '#d58a0c',
  danger: '#dc3b3b',
  info: '#2b87d1',
  neutral: '#7d8794',
}

export function escapeHtml(value: unknown): string {
  return String(value).replaceAll(
    /[&<>"']/g,
    (character) => `&#${character.charCodeAt(0)};`
  )
}

function section(title: string, body: string): string {
  return `<section class="card"><h2>${escapeHtml(title)}</h2>${body}</section>`
}

/** The signatures the channel issued, and what it did with bad ones. */
export function signatureSection(
  checks: QualityState['checks'],
  t: TFunction
): string {
  const samples = (checks.sig_fresh?.metrics?.samples ??
    []) as SignatureSample[]
  const forgeries = (checks.sig_verify?.metrics?.forgeries ?? []) as Forgery[]
  if (samples.length === 0) return ''
  const issued = samples
    .map((sample, index) => {
      const meta = SIGNATURE_META[sample.state]
      const signature = sample.signature
      const facts = signature
        ? `${signature.digest} · ${signature.bytes} bytes`
        : '–'
      return `<tr style="--tone:${TONE_COLORS[meta.tone]}"><td><i class="dot"></i></td><td>${index + 1}. ${escapeHtml(t(sample.name))}</td><td>${escapeHtml(facts)}</td><td><em>${escapeHtml(t(meta.labelKey))}</em></td><td>${escapeHtml(t(sample.reason))}</td></tr>`
    })
    .join('')
  const forged = forgeries
    .map((forgery) => {
      const meta = FORGERY_META[forgery.outcome]
      return `<tr style="--tone:${TONE_COLORS[meta.tone]}"><td><i class="dot"></i></td><td>${escapeHtml(t(forgery.name))}</td><td>HTTP ${forgery.status || '–'}</td><td><em>${escapeHtml(t(meta.labelKey))}</em></td><td></td></tr>`
    })
    .join('')
  return section(t('Signature lab'), `<table>${issued}${forged}</table>`)
}

export function reasoningSection(
  checks: QualityState['checks'],
  t: TFunction
): string {
  const items = (checks.iq?.metrics?.items ?? []) as IQItem[]
  if (items.length === 0) return ''
  const rows = items
    .map(
      (item) =>
        `<tr><td>${item.correct ? '✓' : '✗'}</td><td>${escapeHtml(t(item.dimension))}</td><td>${escapeHtml(t(item.name))}</td><td>${escapeHtml(item.expected)}</td><td>${escapeHtml(item.stated || '–')}</td></tr>`
    )
    .join('')
  return section(
    t('Reasoning test'),
    `<table><tr><th></th><th></th><th></th><th>${escapeHtml(t('Expected'))}</th><th>${escapeHtml(t('Actual'))}</th></tr>${rows}</table>`
  )
}

export function pelicanSection(
  checks: QualityState['checks'],
  t: TFunction
): string {
  const pelicans = (checks.pelican?.metrics?.pelicans ?? []) as Pelican[]
  const figures = pelicans
    .filter((pelican) => pelican.svg)
    .map(
      (pelican) =>
        `<figure><img alt="" src="${escapeHtml(svgImageUrl(pelican.svg ?? ''))}"><figcaption>${escapeHtml(pelican.model)} · ${pelican.score} / 100</figcaption></figure>`
    )
    .join('')
  if (!figures) return ''
  return section(
    t('Pelican drawing'),
    `<div class="grid four">${figures}</div>`
  )
}

export function modelSection(
  models: ModelResult[] | undefined,
  t: TFunction
): string {
  if (!models || models.length === 0) return ''
  const status = (value: ModelResult['status']) =>
    escapeHtml(t(STATE_META[value].labelKey))
  const rows = models
    .map(
      (model) =>
        `<tr style="--tone:${TONE_COLORS[STATE_META[model.status].tone]}"><td><i class="dot"></i></td><td>${escapeHtml(model.model)}</td><td>${model.available ? `${model.latency_ms} ms` : '–'}</td><td>${status(model.signature)}</td><td>${status(model.reasoning)}</td></tr>`
    )
    .join('')
  return section(
    t('Model availability'),
    `<table><tr><th></th><th>${escapeHtml(t('Model'))}</th><th>${escapeHtml(t('Latency'))}</th><th>${escapeHtml(t('Signature'))}</th><th>${escapeHtml(t('Reasoning'))}</th></tr>${rows}</table>`
  )
}
