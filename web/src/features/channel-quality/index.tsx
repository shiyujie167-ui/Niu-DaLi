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
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { SectionPageLayout } from '@/components/layout'

import { CoreVerdicts } from './components/core-verdicts'
import { DomainMatrix } from './components/domain-matrix'
import { EvidenceSheet } from './components/evidence-sheet'
import { FingerprintGrid } from './components/fingerprint-grid'
import { IQPanel } from './components/iq-panel'
import { LaunchBar } from './components/launch-bar'
import { ModelPanel } from './components/model-panel'
import { RecentTests } from './components/recent-tests'
import { ReportActions } from './components/report-actions'
import { VerdictHero } from './components/verdict-hero'
import { useQualityTest } from './hooks/use-quality-test'
import { useRecentTests } from './hooks/use-recent-tests'
import type { CheckId } from './types'

const route = getRouteApi('/_authenticated/channel-quality/')

export function ChannelQuality() {
  const { t } = useTranslation()
  const search = route.useSearch()
  const recent = useRecentTests()
  const test = useQualityTest(recent.add)
  const [selected, setSelected] = useState<CheckId | null>(null)
  const [anonymous, setAnonymous] = useState(false)
  const { state } = test
  const running = state.phase === 'running'

  return (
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
          <LaunchBar
            running={running}
            initialChannelId={search.channel}
            onStart={test.start}
            onStop={test.stop}
          />
          <VerdictHero state={state} anonymous={anonymous} />
          <div className='grid gap-4 xl:grid-cols-[3fr_2fr]'>
            <FingerprintGrid state={state} onSelect={setSelected} />
            <CoreVerdicts state={state} />
          </div>
          <DomainMatrix state={state} onSelect={setSelected} />
          <div className='grid gap-4 empty:hidden xl:grid-cols-2'>
            <IQPanel check={state.checks.iq} />
            <ModelPanel models={state.report?.models} />
          </div>
          <RecentTests recent={recent.recent} onClear={recent.clear} />
        </div>
        <EvidenceSheet
          check={selected ? (state.checks[selected] ?? null) : null}
          onClose={() => setSelected(null)}
        />
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
