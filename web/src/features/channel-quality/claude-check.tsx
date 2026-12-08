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
import { MotionConfig } from 'motion/react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { PublicLayout } from '@/components/layout'

import { LaunchPanel } from './components/launch-panel'
import { QualityBoard } from './components/quality-board'
import { ReportActions } from './components/report-actions'
import { useVisitorLaunchForm } from './hooks/use-launch-form'
import { useQualityTest } from './hooks/use-quality-test'
import { useRecentTests } from './hooks/use-recent-tests'

/** The quality test as a public page, for an address and a key of one's own. */
export function ClaudeCheck() {
  const { t } = useTranslation()
  const recent = useRecentTests('claude-check-recent')
  const test = useQualityTest(recent.add)
  const launch = useVisitorLaunchForm()
  const [anonymous, setAnonymous] = useState(true)
  const { state } = test

  return (
    <MotionConfig reducedMotion='user'>
      <PublicLayout showMainContainer={false}>
        <main className='mx-auto flex w-full max-w-7xl flex-col gap-5 px-3 pt-20 pb-10 sm:px-6 xl:px-8'>
          <header className='flex flex-wrap items-end justify-between gap-3'>
            <div className='min-w-0'>
              <h1 className='text-2xl font-semibold tracking-tight sm:text-3xl'>
                {t('Claude authenticity test')}
              </h1>
              <p className='text-muted-foreground mt-1.5 text-sm text-pretty'>
                {t(
                  'Is it really Claude? Test any address and key in a few minutes.'
                )}
              </p>
            </div>
            {state.report && (
              <div className='flex flex-wrap items-center gap-2'>
                <ReportActions
                  state={state}
                  report={state.report}
                  anonymous={anonymous}
                  onAnonymousChange={setAnonymous}
                />
              </div>
            )}
          </header>
          <QualityBoard
            launch={launch}
            state={state}
            invitation={t('Enter your key and start the test')}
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
        </main>
      </PublicLayout>
    </MotionConfig>
  )
}
