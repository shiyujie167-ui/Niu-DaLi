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
import { type ReactNode, useState } from 'react'

import { cn } from '@/lib/utils'

import type { LaunchFormState } from '../hooks/use-launch-form'
import type { RecentTest } from '../hooks/use-recent-tests'
import { plannedChecks } from '../lib/catalog'
import type { CheckId, QualityState } from '../types'
import { CoreVerdicts } from './core-verdicts'
import { DomainMatrix } from './domain-matrix'
import { DriftPanel } from './drift-panel'
import { EvidenceSheet } from './evidence-sheet'
import { IQPanel } from './iq-panel'
import { ModelPanel } from './model-panel'
import { PelicanPanel } from './pelican-panel'
import { RecentTests } from './recent-tests'
import { SignatureLab } from './signature-lab'
import { VerdictHero } from './verdict-hero'

/** A test and its results, below the form that starts it. */
export function QualityBoard(props: {
  launch: LaunchFormState
  state: QualityState
  invitation: string
  recent: RecentTest[]
  onClearRecent: () => void
  children: ReactNode
}) {
  const [selected, setSelected] = useState<CheckId | null>(null)
  const { launch, state } = props
  // Before the first run, the page shows the checks the settings ask for.
  const preview: QualityState =
    state.phase === 'idle'
      ? {
          ...state,
          plan: plannedChecks({
            options: launch.form.options,
            models: launch.target?.models ?? [],
            officialKey: launch.form.officialKey,
          }),
        }
      : state
  const hasSignatures = preview.plan.includes('sig_fresh')

  return (
    <>
      {/* Room for the cards' outer ring, which a scroll area would clip. */}
      <div className='flex flex-col gap-4 p-px'>
        {props.children}
        <VerdictHero state={state} invitation={props.invitation} />
        <div
          className={cn(
            'grid grid-cols-1 items-start gap-4',
            hasSignatures && 'xl:grid-cols-[3fr_2fr]'
          )}
        >
          <SignatureLab state={preview} onSelect={setSelected} />
          <CoreVerdicts state={state} />
        </div>
        <DomainMatrix state={preview} onSelect={setSelected} />
        <div className='grid grid-cols-1 gap-4 empty:hidden xl:grid-cols-2'>
          <IQPanel check={state.checks.iq} />
          <PelicanPanel check={state.checks.pelican} />
          <ModelPanel models={state.report?.models} />
          <DriftPanel check={state.checks.drift} />
        </div>
        <RecentTests recent={props.recent} onClear={props.onClearRecent} />
      </div>
      <EvidenceSheet
        check={selected ? (state.checks[selected] ?? null) : null}
        onClose={() => setSelected(null)}
      />
    </>
  )
}
