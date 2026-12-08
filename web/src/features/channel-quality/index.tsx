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

import { LaunchPanel } from './components/launch-panel'
import { QualityBoard } from './components/quality-board'
import { ReportActions } from './components/report-actions'
import { useLaunchForm } from './hooks/use-launch-form'
import { useQualityTest } from './hooks/use-quality-test'
import { useRecentTests } from './hooks/use-recent-tests'

const route = getRouteApi('/_authenticated/channel-quality/')

export function ChannelQuality() {
  const { t } = useTranslation()
  const search = route.useSearch()
  const recent = useRecentTests('channel-quality-recent')
  const test = useQualityTest(recent.add)
  const launch = useLaunchForm(search.channel)
  const [anonymous, setAnonymous] = useState(true)
  const { state } = test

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
          <QualityBoard
            launch={launch}
            state={state}
            invitation={t('Choose a channel and start the test')}
            recent={recent.recent}
            onClearRecent={recent.clear}
          >
            <LaunchPanel
              launch={launch}
              running={state.phase === 'running'}
              anonymous={anonymous}
              onAnonymousChange={setAnonymous}
              onStart={test.start}
              onStop={test.stop}
            />
          </QualityBoard>
        </SectionPageLayout.Content>
      </SectionPageLayout>
    </MotionConfig>
  )
}
