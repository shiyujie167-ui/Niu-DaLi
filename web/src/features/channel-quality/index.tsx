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
import { getRouteApi } from '@tanstack/react-router'
import { MotionConfig } from 'motion/react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { SectionPageLayout } from '@/components/layout'
import { cn } from '@/lib/utils'

import { CoreVerdicts } from './components/core-verdicts'
import { DomainMatrix } from './components/domain-matrix'
import { DriftPanel } from './components/drift-panel'
import { EvidenceSheet } from './components/evidence-sheet'
import { IQPanel } from './components/iq-panel'
import { LaunchPanel } from './components/launch-panel'
import { ModelPanel } from './components/model-panel'
import { PelicanPanel } from './components/pelican-panel'
import { RecentTests } from './components/recent-tests'
import { ReportActions } from './components/report-actions'
import { SignatureLab } from './components/signature-lab'
import { VerdictHero } from './components/verdict-hero'
import { useLaunchForm } from './hooks/use-launch-form'
import { useQualityTest } from './hooks/use-quality-test'
import { useRecentTests } from './hooks/use-recent-tests'
import { plannedChecks } from './lib/catalog'
import type { CheckId, QualityState } from './types'

const route = getRouteApi('/_authenticated/channel-quality/')

export function ChannelQuality() {
  const { t } = useTranslation()
  const search = route.useSearch()
  const recent = useRecentTests()
  const test = useQualityTest(recent.add)
  const launch = useLaunchForm(search.channel)
  const [selected, setSelected] = useState<CheckId | null>(null)
  const [anonymous, setAnonymous] = useState(true)
  const { state } = test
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
    <MotionConfig reducedMotion='user'>
      <SectionPageLayout stackActionsOnMobile>
        <SectionPageLayout.Title>
          {t('Claude channel quality')}
        </SectionPageLayout.Title>
        <SectionPageLayout.Actions>
          {state.report && (
            <ReportActions
              state={state}
              report={state.report}
              anonymous={anonymous}
              onAnonymousChange={setAnonymous}
            />
          )}
        </SectionPageLayout.Actions>
        <SectionPageLayout.Content>
          {/* Room for the cards' outer ring, which the scroll area would clip. */}
          <div className='flex flex-col gap-4 p-px'>
            <LaunchPanel
              launch={launch}
              running={state.phase === 'running'}
              anonymous={anonymous}
              onAnonymousChange={setAnonymous}
              onStart={test.start}
              onStop={test.stop}
            />
            <VerdictHero state={state} />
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
            <RecentTests recent={recent.recent} onClear={recent.clear} />
          </div>
          <EvidenceSheet
            check={selected ? (state.checks[selected] ?? null) : null}
            onClose={() => setSelected(null)}
          />
        </SectionPageLayout.Content>
      </SectionPageLayout>
    </MotionConfig>
  )
}
