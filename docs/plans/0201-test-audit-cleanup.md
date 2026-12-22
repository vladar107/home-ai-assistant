# 0201 — Test audit cleanup

Status: `in-progress`

## Context

The test suite has grown to about 2,600 tests and 124,000 lines. An audit broke the code on purpose
near every test, compared the tests that notice the same breaks, read the ones whose every catch was
shared, and measured where the time goes. Nearly every test can notice a real break. The race run's time goes
mostly into race checks of the third-party SQLite library, not into useless tests.

## Goal

The race run takes a fraction of its CPU time, duplicated tests exist once, tests do not depend on
how fast the machine is, and the gaps found are closed. No behaviour loses its only test.

## Decisions

- The race run leaves `modernc.org` packages uninstrumented
  (`-gcflags='modernc.org/...=-race=false'`). Races in this repository's code are still reported;
  races inside the library, or on memory it shares with our code, are not.
- A test is deleted only after the break it notices is shown to fail its covering test too. An assertion
  only it held moves into the covering test first.
- Listed deletions that touch authorization, outside content, private data, or per-user cascades stay,
  even where another test looks equivalent.
- Tests that wait a fixed time for "nothing happened" wait for a later known event instead.

## Approach

1. Race run without SQLite instrumentation in CI and the documented command; the memory package's
   daily fixture copies the migrated template; the wiring tests run in parallel; the bus fixture
   builds its archive once; lookups that wait out a real limit get a settable one.
2. Fix the two tests that search session files for four digits of the sample phone number (HAI-28).
3. Merge, then delete, one commit per area, in the order the notes below require.
4. Rewrite the timing-dependent and overlong tests; shorten the migration tests with `migrateUpTo`.
5. Add tests for the gaps: a successful snooze of a reminder, a rejected proposal that never runs, a
   token refresh by a client with a secret, the result of the intent check, a forwarded message that
   cannot switch the conversation language, and migrations 012 and 026 over existing rows.

## Files affected

- `.github/workflows/ci.yml`, `README.md`, `docs/operations.md`, and test files under `internal`.

## Validation

- Formatting, module, vet, build, plan, full test, and race checks.
- A planted race is still reported, and the breaks used for each deletion fail the covering test.

## Risks and open questions

- A covering test may later be deleted or weakened; the lists name it, so each commit checks it.
- Line numbers are those of commit 7261ad5.

## Tests to change

"high" and "medium" give the confidence that nothing is lost.

### Telegram, files a to l

Files without a directory are in `internal/telegram`; `act:821` means `act_integration_test.go:821`.

#### Delete

- `act:821 TestThumbsDownOnAQuietTurnsCardReconsidersIt` (15 lines): act:871 TestAReconsiderThatProposesNothingLeavesTheCardConfirmable (same steps and quoted answer, then confirms); card origin asserted in act:943 and act:991; high
- `act:837 TestReplyToACardReturnsToItsConversation` (6 lines): act:719 TestReplyToADoneMessageReturnsToItsConversation (same helper); card origin asserted in act:943 and :991; replies and reactions share one `ReplyOrigin` lookup; medium
- `act_memory_notion:147 TestReconsiderLessonStillProposes` (22 lines): learn:39 TestThumbsDownProposesOneLearnedInstruction (awaits confirmation, learned prefix, buttons, entry only after confirm); high
- `approval_intent:149 TestIntentCheckLeavesRequestedActionAlone (1 fix commit)` (10 lines): approval_intent:172 TestIntentCheckSeesConfirmationWithThePriorRequest (same 0.9 probability, not warned, one request); high
- `card:246 TestCardWithALongReplyArrivesAsPhotoThenText` (19 lines): card:321 TestCardTextFailureAfterThePhotoIsRetriedWithoutASecondPhoto, row "uncaptioned"; first add the one extra assertion there, `parseMode == ""`; high
- `card:591 TestScheduledCardSurvivesANewConversation (1 fix commit)` (22 lines): card:564 TestStartupSweepAndNewSessionRemoveStagedCards (/new keeps the schedule card) and card:423 (its delivery and caption); medium
- `choose:44 TestChosenConfirmRunsTheKeptChangesAndLeavesOutTheRest` (28 lines): changes_widget:271 TestChangesWidgetConfirmKeepsTheFirstAndLeavesOutTheSecond (caption, states, notice, replay) and choose:174 (left-out text, statuses); medium
- `choose:97 TestChosenConfirmPassesOverAWithdrawnChange` (19 lines): approval/choose_test.go:86 (same flags and caption, withdrawn during the race) and changes_widget:310 (earlier withdrawal); medium
- `conversation_language:147 TestASwitchDuringATurnReachesTheRestOfTheTurn` (35 lines): conversation_language_turn:137 TestConversationLanguageShowsNothingAndReachesTheCardOfItsTurn (Russian before, English card after a real switch); high
- `language_approval:59 TestRussianUserGetsRussianProposalButtons` (18 lines): conversation_language:183 (same offer, labels, callbacks), also :247; high
- `attachment:209 TestUnsupportedAndOversizedMediaAreAnswered` (26 lines): attachment:415 TestOneUnusableFileDoesNotCostTheOthers (both texts, nothing persisted) and commands_language:154 TestRefusedMessagesReadInRussian (single-message path); medium
- `location:122 TestVenueShareNamesTheVenue (1 fix commit)` (13 lines): location_forward_test.go:47 TestOwnVenueTextIsQuotedInTheTurnLine (same reply and line, plus escaping); high

#### Merge

- `bus:12, flights:35, grafana:25, homeassistant:20, ns:21 TestTrainsHiddenWithoutOperatorKey, web:84 TestWebAccessHiddenWhileDisabledGlobally (last two not on my list)` (~80 lines): into one "unconfigured assistant" test: one harness, one /settings, one turn, a table of forbidden labels, button prefixes (and `nav:monitoring`) and tools; keep `WebSearch == false`; high
- `approval_intent:134, :160, :255, :264, :277` (~50 lines): into one table on `IntentChecker.Mismatch` in judgment/, beside TestIntentDecisionsAreRecorded, which today discards the returned bool. Keep the opt-in, redaction and suspicious assertions, plus one Telegram test for the stored `warned` flag; medium
- `attachment:511 TestNewSessionRemovesStoredAttachments` (~25 lines): into attachment:124 TestPDFIsReadAsTextFromACacheThatNewRemoves (files after /new): add zero `conversation_attachments` rows, which sessions:124 does not check. Private data, so do not simply delete; medium
- `attachment:53 TestPhotoWithoutCaptionStillStartsATurn` (21 lines): into attachment:309 TestConversationHoldsAnyNumberOfFiles (12 captionless photos): add the non-empty message assertion; high
- `changes_widget:403 TestChangesWidgetEditRefusedForGoodRepliesTheText` (16 lines): into changes_widget:524 TestChangesWidgetLongOutcomeRepliesAreSplit (same refused edit): add "Done. Saved A." / "Done. Saved B."; high
- `connection:298 TestUnconnectedPrincipalGetsGuidance` (26 lines): into connection:273 TestAccountBoundToAnotherPrincipalIsRejected (same reply, no model call): add the telemetry outcome error/not_connected, asserted nowhere else in telegram; medium
- `content_intake:112 TestForwardedInvoiceRejectRunsNothing` (~15 lines): into content_intake:86 as a Reject variant; unique part: the record stays after Reject. Generic rejection is in approval:386 and approval_batch:149; medium
- `looseends:182 TestLooseEndNudgeOfTheUsersOwnItemsIsNotOutside` (17 lines): into looseends:382 TestLooseEndScanFindingsGetASecondNudgeThatHeadsUpSees: assert one report with external=0 and one with external=1. Keep both assertions (exposure); high
- `location:269 TestPrivacyMentionsLocationsWhenEnabled` (9 lines): into location:77 TestSharedPinIsAcknowledgedWithoutATurnAndInformsTheNextOne: add the /privacy assertion; medium
- `jobs_watch_language:12 TestJobsDescribeJobsAndWatchesInRussian` (~15 lines): `watch.SummaryIn` half into watch/language_integration_test.go:165 TestWatchDescriptionReadsInRussian (seen by name only); /jobs half into lists_language:103 TestJobsReadInRussian (its harness needs `watches`); medium

#### Rewrite

- `draft:294 TestQuickTurnTypesWithoutADraft` (0 lines): real time: fails if the machine stalls past the 200 ms draft delay, and `wantIndicatorsQuiet` sleeps 10 + 400 ms; inject a clock/ticker; medium
- `draft:315 TestTurnIndicatorsStopWithTheTurn` (~12 lines): same sleeps; the cancel subtest is covered by draft:341 TestDraftStopCancelsOnlyTheTurnItShows, keep only "error"; medium
- `flight_notice:34 TestFlightMessageReachesTheNextTurnAsAHouseholdNotice (1 fix commit)` (0 lines): walks the clock in 10-minute steps for up to 40 h, two loop cycles each; jump to the due time or seed the update; medium
- `events:467 TestARetriedDeliveryReusesItsAssessment` (0 lines): 100 ms "no call" wait; stop the harness, then check the channel; medium
- `approval_batch:114 and approval_batch:182` (0 lines): 100/300 ms "no edit" waits, plus 100 ms in `proposeLongBatch`; check after a later known event or after stop; medium
- `approval:431 TestProposalsOfOneTurnAreConfirmedTogetherAndRunPastAFailure` (0 lines): 200 ms wait for a second message; same remedy; medium
- `attachment:385 TestThePollerStopsWaitingForMorePhotos` (0 lines): lower bound of 2 images depends on a real quiet period (constant not checked); inject the wait; medium

### Telegram, files m to z

Files without a directory are in `internal/telegram`; `_it` stands for `_integration_test.go`.

#### Delete

- `proactive_it:82 TestHeadsUpNotesFitTheJobLimit` (6 lines): Checks the length of a constant that starts as one short sentence. The real limit is 10000 (schedule/modelturn.go:26), not 1000. proactive_it:154 TestHeadsUpSwitchCreatesResumesAndDeletesItsJob creates the job with these notes; high
- `research_it:128 TestResearchReactionClassesAreTheConversationClasses` (7 lines): Compares constants. research_it:136 TestReactionsOnResearchMessagesAreKeptOnTheirFinds sends real reactions and compares the stored class with research.Reaction*, so drift fails there; high
- `settings_it:124 TestRemovedConnectionCommandsGetHelp (fix)` (11 lines): The three commands are now ordinary unknown commands. help_it:36 TestHelpListsTheRegisteredCommands asserts the full help reply to /unknown; high
- `trips_it:162 TestTripMessagesAreSilentUnlessUrgent` (17 lines): tripmailwatch_it:13 TestBookingMailReachesTheTripsTabAtNight asserts a silent "changed" message and an audible "cancelled" one through the real path; high
- `tripupdates_it:209 TestACalendarChangeSendsNoTripNews` (22 lines): Tests a removed feature. No non-test Go file in store/sqlite or trip mentions calendar_snapshot, and migration 082 clears it. trip/updates_integration_test.go:492 checks the prompt has no calendar parts; medium
- `review_it:628 TestWeeklyReviewIgnoresAnOldBacklogPart` (19 lines): Only a reply in the old format has a "backlog" part. Delete it together with the tolerated `Backlog` field in memory/review.go:493, or keep both; medium
- `schedule_model_it:87 TestHeadsUpFallsBackWhenItsDefaultIsNotOffered` (19 lines): schedule_model_it:62 TestScheduledRunsUseTheJobModel covers the Heads-up default, plus fallback and its log for a retired model. schedule/modelturn.go runModel uses one fallback path for both; medium
- `schedule_language_it:174 TestEnglishUserKeepsScheduleOutcomes` (21 lines): schedule_it:119 (English "Next:" and "First run"), conversation_language_it:55 (English Done and "Undone."). Lost: the direct check that outcome equals user_outcome; medium
- `outside_origin_it:37 TestRemindersAreSetAtOnceAndUndone` (28 lines): schedule/reminder_exposure_test.go:203 TestReminderIsSetAtOnceAndUndone (set, id, undo) and reminder_it:448 TestReminderAfterOutsideContentNeedsConfirmation. Lost: undo of a reminder through the real approvals service, and the OutsideAt zero check; medium
- `services_it:241 TestServicesOAuthEntryIsOfferedAndWaitsForASignIn` (39 lines): services_oauth_rows_it:58 (page "Needs connecting"), mcp_oauth_it:197 (switch on without a grant offers no tools and does not reach the server). Lost: the Services button for a user who sees only the OAuth entry; medium
- `triptake_it:493 TestADeletedTakenTabIsReplaced` (27 lines): triptabs_it:359 TestADeletedTripTabIsMadeAgainWithAFreshSummary (gone tab) and triptake_it:691 TestNewAndCloseInATakenTab (a taken tab that disappears is replaced). Covered only by the two together; medium
- `widget_it:524 TestWidgetTapContinuesInTheProposalsTab` (23 lines): changes_widget_it:550 TestChangesWidgetKeepTapContinuesInItsTabAndWorksWithWidgetsOff has the same tab 50, quote and continuation asserts, for a changes widget rather than a single proposal; medium
- `widget_it:1017 TestWidgetShowsNoIntentWarning (fix)` (18 lines): approval/language_test.go:330 TestWarnedProposalShowsNoWarning checks warned=1 and no warning in caption or body. It checks a bundle after a press, not the first send of one proposal, so keep this test if that matters; medium
- `turn_language_it:37 TestUsageLimitTurnRepliesInRussian` (14 lines): conversation_provider_test.go:45 (quota path) and turn_language_it:17 (the other reply in the same turn/engine.go function, in Russian). locale/catalog_test.go:17 checks that the catalog is complete; medium

#### Merge

- `ns_it:21 TestTrainsHiddenWithoutOperatorKey` (21 lines): into the new table test; high
- `web_it:84 TestWebAccessHiddenWhileDisabledGlobally` (21 lines): same; keep the WebSearch=false check; high
- `typesafe_it:61 TestTypeSafeSectionAbsentWithoutTypeSafe` (10 lines): same; high
- `bus_it:12 TestBusesHiddenUnlessEnabled (not listed)` (20 lines): same; high
- `flights_it:35 TestFlightStatusHiddenWithoutOperatorKey (not listed)` (20 lines): same; high
- `homeassistant_it:20 TestHomeHiddenWithoutOperatorToken (not listed)` (12 lines): same; high
- `grafana_it:25 TestMonitoringHiddenWithoutOperatorToken (not listed)` (12 lines): same; also check nav:monitoring; high
- `web_it:209 TestScheduledTurnCarriesWebAccess (fix)` (19 lines): into search_check_it:304 TestScheduledRunDeniesWhatAChatTurnWouldHold: same web-enabled scheduled run, already asserts WebSearch; add fetch_page and weather_forecast to its asserts; high
- `reminder_it:332 TestScheduledTurnIsNotOfferedReminderTools (fix)` (33 lines): into schedule_it:119, which checks schedule_propose and schedule_remove: add reminder_set and reminder_cancel, and the refused reminder_set call. The jobs:run path is in schedule_it:379; high
- `unattended_language_it:84 TestBackgroundTaskMessageIsToldTheChosenLanguage` (18 lines): into turn_language_it:52 TestBackgroundTaskCardReadsInRussian: same setup and task; add the language line check on the task message and its absence from the chat message; high
- `memory_it:532 TestMemoryPrivacyLineAndCommandRegistration` (12 lines): into help_it:36: add "/memory" beside "/jobs". The exact privacy text is already in ns_it:43 and web_it:132; high
- `model_it:310 TestModelIsInTheMenuAndHelp` (13 lines): into help_it:36: add "/model" the same way (service.go:337 registers it when the model command is enabled); medium
- `status_it:184 TestUsageShowsTheSubscriptionUsageAlone` (6 lines): into status_it:71: send /usage at the end; high
- `status_it:164 TestPrivacyAndHelpMentionTheModelCommandAndUsageRead` (14 lines): into help_it:56 TestAppHelpShowsTheSettingsPagesTheUserSees: add topic "model". The usage privacy line is in the privacyLines helper, used by exact-match tests; medium
- `silent_offer_it:120 TestRoutineOfferIsStoredSilentAndResentSilently` (15 lines): into silent_offer_it:75 as a third case; only the offer call differs; high
- `parcels_lifecycle_it:58 TestWithoutAnAssignedEntryEvenAForwardedNumberIsFollowedByMail` (10 lines): into parcels_wiring_it:213 TestParcelTrackWithoutAnAssignedEntryIsFollowedByMail as a second row with outside_read first. Its name says "forwarded", but it forwards nothing; medium
- `parcels_lifecycle_it:166 TestARestoredParcelGetsASilentCardFromTheBaseline` (32 lines): into parcels_wiring_it:260: its name promises new cards but it stops before the cycle; add the cycle and the silent card check; medium
- `personal_settings_it:205 TestPersonalDetailIntakeTakesTheCorrectionAfterInvalidInput` (14 lines): into personal_settings_it:155: after the last refusal send a valid value and check it is saved. personal_settings_it:248 covers only the correction after a card number; medium
- `settings_language_it:168 TestRussianSettingsPagesKeepTheirButtonsInRussian` (16 lines): into settings_language_it:127: keep the keyboard in settingsPage and call wantRussianPageButtons for every walked page, which also covers more pages; medium
- `search_memory_language_it:105 TestStaleMemoryMergeReadsInRussian` (12 lines): into search_memory_language_it:79 as a second review, the way review_it:359 does in English; medium
- `settings_language_it:575 TestLocationSharingRefusalsReadInRussian` (8 lines): into commands_language_it:154 TestRefusedMessagesReadInRussian: add a pin; medium

#### Rewrite

- `tripupdates_it:315 TestAWatchAlertsRewriteIsAskedAsBefore (fix)` (15 lines): Freezes the whole prompt text, so any wording change fails. Check only the language, the original text and the trimmed answer, or add the trim check to unattended_language_it:105; medium
- `triptake_it:773 TestTakingAnEndedTripsTabHoldsBothTrips` (0 lines): Reads the private lock map tabSet.feedLocks by a hand-built key and calls TryLock, so a refactor breaks it with no change in behaviour. Start a second real operation on the ended trip and check it finishes only after the gate opens; high
- `status_it:152 TestStatusGivesUpOnASlowUsageRead` (0 lines): Waits the real 3 s of statusUsageTimeout (status.go:19). Make the timeout a field; high
- `status_it:123 TestStatusUsageFailuresShowNoProviderDetail` (3 lines): Five full harness starts, but status.go has two branches. Drop the unavailable, unauthorized and deadline rows; keep "not connected" and "provider text"; medium
- `tasks_it:297 TestBackgroundTaskTimeLimitYieldsPartialReport (fix)` (0 lines): The task has a real 300 ms limit while the test must also receive the run, an edit and a reply, so a loaded machine can fail it. Use a limit the test controls; medium
- `turn_language_it:17 TestTimedOutTurnRepliesInTheUsersLanguage` (0 lines): Real 300 ms turn timeout; if the runtime starts later than that, receive() waits for a call that never comes. Same in card_it:371; medium
- `parcels_it:850 TestStopTrackingTransientFailureDoesNotStallTheUpdate (fix)` (1 lines): time.Sleep(50ms) before "no retry". Use a following /status as the barrier, as parcels_it:605 does; high
- `proactive_it:18 TestQuietScheduledRunSendsNothing` (1 lines): time.Sleep(50ms) before "no message". Use a following command as the barrier; high
- `silent_turn_it:40 TestASilentProposalTurnSendsOnlyTheCard` (1 lines): expectNoMessage(settle), a fixed 300 ms wait. Use a following command; medium
- `silent_turn_it:59 TestASilentReplyAfterAFailedWriteSaysTheChangeFailed` (2 lines): Same, two waits. The other two tests in the file use settle as well; medium
- `reminder_it:109 TestReminderIsDeliveredOnceWithoutModelOrSubscription` (3 lines): Three "nothing within N ms" waits (200 ms). The run count of 1 already proves single delivery; medium
- `placeholders_search_it:10 TestWebSearchWithAPlaceholderIsDenied` (1 lines): expectNoMessage(100ms) is redundant next to the zero-approvals check. Keep the rest; medium
- `schedule_it:119 TestScheduledJobIsProposedConfirmedRunAndDelivered (fix)` (5 lines): 102 lines over the whole life of a job. Three expectNoRuntimeCall waits stand beside row counts that already prove the point. Keep the behaviour; medium
- `widget_it:438 TestWidgetsSettingsPageReplacesConfirmations` (6 lines): Drop the parts about the removed "confirmations" button and help topic if no such old message matters any more. Keep the privacy and help checks; medium

### Store and domain packages

#### Delete

- `internal/eval/case_test.go:24 TestRepositoryCasesLoad` (6 lines): internal/eval/fakes_test.go:242 TestCasesNameOnlyToolsTheirWorldOffers (loads evals/cases, fatal on error); high
- `internal/eval/compare_test.go:48 TestPairedDifferencesOfIdenticalRatesFindsNothing` (8 lines): internal/eval/compare_test.go:119 TestComparingARunWithItselfReportsNoDifference; only "SE == 0" is not repeated, so add it there; medium
- `internal/eval/fakes_test.go:278 TestToolNameCheckFailsForAToolTheWorldLacks` (27 lines): tests only the test helper namedTools; its "no home/mcp tools without the section" part is in fakes_test.go:242; high
- `internal/eval/compare_test.go:281 TestImportRunDirReadsResultAndReview` (29 lines): internal/eval/store_test.go:240 TestAStoreOfThePreviousSchema... and judge_test.go:812 TestAJudgedRunReplays...; ImportRun and ImportAll both go through ImportRunDir; medium
- `internal/looseend/looseend_integration_test.go:151 TestATombstoneBlocksRedetection` (16 lines): internal/looseend/scan_integration_test.go:262 TestScanDoesNotTrackADroppedItemAgain + TestExportRestoresItemsIntoAnotherDatabase (OutcomeTombstoned); medium
- `internal/looseend/scan_integration_test.go:234 TestScanMergesOnlyWithinAThread` (27 lines): internal/looseend/looseend_integration_test.go:136 TestAThreadMergesOnlyTheSameDeadline + TestCapsHold (same file); ThreadRef taken from mail is asserted at scan_integration_test.go:197; medium
- `internal/looseend/scan_integration_test.go:337 TestScanCapsHold` (30 lines): TestCapsHold in looseend_integration_test.go + scan_integration_test.go:876 (sender cap) and :898 TestScanKeepsABackfillMessageACapHeldBack (scan cap); high
- `internal/parcel/tracker_test.go:532 TestBaselineWithNothingToTrackPostsNoSummary` (9 lines): internal/parcel/tracker_recovery_test.go:144 TestARestartWithNothingStoredDoesNotBaselineAgain; high
- `internal/schedule/travel_test.go:470 TestAHeadsUpWhoseTextTheUserChangedKeepsIt` (9 lines): internal/schedule/travel_test.go:341 TestHeadsUpTheUserChangedIsLeftAlone (same user text, UpdatedAt unchanged); medium
- `internal/store/sqlite/parcels_merge_test.go:148 TestStatusOnlyMovesForwardExceptForProblems` (26 lines): rule: internal/parcel/parcel_links_test.go:57 TestStatusSupersedes; store wiring (parcels.go:197 only calls Status.Supersedes): parcels_merge_test.go:17 TestOrderMailAfterAHandOffUpdatesTheSameParcel; medium
- `internal/trip/service_integration_test.go:481 TestEndNoticeIsDueWhenAStartedTripEnds` (16 lines): internal/trip/loop_integration_test.go:62 TestLoopSendsEachNoticeOnceAcrossRestarts (nothing more after the start notice, end notice at EndsAt); high
- `internal/trip/service_integration_test.go:185 TestPastCheckInSetsNoReminderAndIsReported` (16 lines): internal/trip/tools_integration_test.go:90 TestChatTripAddActsAtOnceAndNamesUnsetReminders (past one named, others kept) + service_integration_test.go:587 TestCheckInWithinTheCurrentMinuteIsPast (UnsetPast); high
- `internal/trip/service_integration_test.go:715 TestDateOnlyEndReadsAsThePreviousDay` (12 lines): internal/trip/tools_integration_test.go:90 (stored end is 11-07 00:00) + :195 TestTripListShowsBookingsAndWhichHaveNoReminder ("to 2026-11-06" through the same EndLabel); high
- `internal/trip/scan_integration_test.go:384 TestBookingFoundByFarAndNearScansIsOfferedOnce` (17 lines): scan_integration_test.go:334 TestScanWindowFollowsTheLastSuccessfulScan (180 then 8 days), :166 TestScanOffersEachBookingOnceAndPlansNothing (one card, no lines), service_integration_test.go:237 TestSuggestDeduplicatesByBookingFingerprint ("abc-123"); medium
- `internal/store/sqlite/trips_test.go:136 TestMarkingTripUpdateAttemptKeepsTheRestOfTheState` (24 lines): trips_test.go:242 and internal/trip/updates_integration_test.go:430; high

#### Merge

- `internal/eval/warnlog_test.go:66 TestRunWritesNoRunLogWhenNothingWasLogged` (13 lines): "run.log absent" assertion in internal/eval/runner_test.go:130 TestRunPlaysTrialsChecksThemAndWritesTheReport; high
- `internal/eval/world_test.go:291 TestSeededConnectorsAnswerTheToolsThatReadThem` (28 lines): rows in internal/eval/fakes_test.go:83 TestSeededFakesAnswerTheToolsThatReadThem (in a second batch, because of the tool budget); high
- `internal/eval/world_test.go:605 TestThumbsDownStartsAReconsiderTurn` (11 lines): its two assertions (message has prompt.Reconsider, reply not empty) into the test at world_test.go:637; high
- `internal/eval/operator_test.go:205 TestAWindowAboveTheThresholdRefusesAndIsNamed` (16 lines): "error does not name five-hour" in internal/eval/runner_test.go:318 TestRunRefusesWhenTheQuotaIsTooHigh; high
- `internal/parcel/tracker_recovery_test.go:226 TestACardWithoutOneIsSentOnTheNextPass` (12 lines): a StatusUnknown parcel in tracker_recovery_test.go:194 TestCardsAreRepairedWhileHomeAssistantIsDown; medium
- `internal/research/job_integration_test.go:496 TestAPrivateEarlierFindMakesTheFindAndNotesPrivate` (14 lines): table with :471 TestAnOutsideEarlierFindMakesTheFindAndNotesOutside; keep both rows (privacy); high
- `internal/research/job_integration_test.go:414 TestPrivateNotesStayPrivateAndMakeTheFindPrivate` (18 lines): table with :381 TestOutsideNotesStayOutsideAndMakeTheFindOutside; keep both rows (privacy); high
- `internal/research/research_integration_test.go:160 TestPrivateMarkStaysUntilTheNotesGo` (20 lines): table with :124 TestOutsideMarkStaysUntilTheNotesGo; keep both rows (privacy); medium
- `internal/schedule/travel_test.go:419 TestARenamedHeadsUpOnTheOldScheduleIsMoved` (10 lines): name one legacy row "Morning brief" in :307 TestHeadsUpRunsEachMorningAndOldSchedulesMoveOnce and assert the name is kept; high
- `internal/store/sqlite/assistant_mail_test.go:53 TestAssistantMailNewestSeenInternalDateIsEmptyOnAFreshStore` (7 lines): first assertion of :19 TestAssistantMailRecordSeenIsIdempotentAndRoutesToEveryPrincipal; high
- `internal/store/sqlite/assistant_mail_test.go:308 TestAssistantMailRecordSeenToleratesTheSamePrincipalTwice` (12 lines): duplicate route for one message in :19; high
- `internal/store/sqlite/trips_test.go:58 TestSentTripUpdateWithKnownReferenceIsIgnored` (14 lines): trips_test.go:33 TestSentTripUpdatesListNewestFirstWithLimit: record a repeated reference, and the same reference from another source; medium
- `internal/trip/scan_integration_test.go:193 TestIgnoredTripIsNeverOfferedAgain` (13 lines): service_integration_test.go:237: make the find after Dismiss end a day later and spell it "abc-123"; scan silence for a known trip is in scan_integration_test.go:166; medium
- `internal/trip/scan_integration_test.go:275 TestScanReportsAFailedCheck` (7 lines): scan_integration_test.go:362 TestUnreadableOrFailedScanRecordsNothing: also assert not Quiet and Text not empty for not_connected; high
- `internal/trip/proposal_language_integration_test.go:117 TestEnglishUserTripProposalAndOutcomeStayEnglish` (10 lines): tools_integration_test.go:116 TestTripAddAfterOutsideContentIsProposedAndConfirmMakesIt: assert the Summary prefix and an empty UserText; high
- `internal/trip/tools_integration_test.go:319 TestEndNowIsNotProposedForATripThatIsNotUnderWay` (6 lines): tools_integration_test.go:180 TestTripUpdateEndNowEndsAnActiveTrip: call end_now once before moving the clock, expect IsError; high
- `internal/trip/updates_integration_test.go:881 TestTripUpdatesDropTappableWords` (8 lines): one more item in :553 TestTripUpdatesCarryNoLinksAndNameTheirOrigin; high

#### Rewrite

- `internal/store/sqlite/approval_language_test.go:11 (062)` (24 lines): 
- `internal/store/sqlite/approvals_test.go:16 (027) TestMigrationDirectApprovalsKeepsExistingRows` (24 lines): 
- `internal/store/sqlite/conversation_history_test.go:11 (015)` (24 lines): 
- `internal/store/sqlite/conversation_language_test.go:80 (073)` (24 lines): 
- `internal/store/sqlite/job_reports_test.go:94 (028)` (24 lines): 
- `internal/store/sqlite/lane_models_test.go:9 (041)` (24 lines): 
- `internal/store/sqlite/schedules_test.go:233 (011) TestMigrationOneTimeJobsKeepsExistingRows` (24 lines): 
- `internal/store/sqlite/switches_test.go:21 (040) TestMigrationIntegrationSwitchesKeepsEachUsersState` (24 lines): 
- `internal/store/sqlite/tabs_test.go:14 (032) TestMigrationTabsKeepsExistingRows` (24 lines): 
- `internal/store/sqlite/tabs_test.go:105 (036) TestMigrationExistingTabNamesKeepsTabsAlreadyOpen` (24 lines): 
- `internal/store/sqlite/watches_test.go:12 (022) TestMigrationHomeWatchesKeepsExistingRows` (24 lines): 
- `internal/store/sqlite/watches_test.go:116 (025) TestMigrationAgentWatchesKeepsExistingRows` (24 lines): 
- `internal/store/sqlite/exposure_test.go, loops at :30 (017) and :128 (020)` (48 lines): 
- `internal/store/sqlite/approvals_test.go:16 (same test, touched by 1 fix commit)` (0 lines): asserts the whole direct-approval, undo and restart lifecycle inside a migration test; move that into its own test, drop nothing; medium
- `internal/parcel/tracker_test.go:727 TestParcelsOffStopsEverythingAndOnEditsTheCardsBack` (3 lines): the wall-clock check `time.Since(begin) > time.Second` can flake on a loaded machine; drop only that; medium
- `internal/trip/scan_integration_test.go:303 TestScanNamesThreeContiguousCalendarWindows (touched by 1 fix commit)` (10 lines): the "spans 60 days" part checks dates written in the test itself, so it cannot fail; keep the prompt check; high
- `internal/store/sqlite/reply_feedback_test.go:111 TestReplyFeedbackGoesWithTheReplyRecords` (9 lines): the `DELETE FROM principals` half cannot occur; keep the session half (DeleteClosedConversations does delete sessions); medium

### Connectors

Paths are relative to `internal/connectors` unless they start with `internal/`.

#### Delete

- `calendar/calendar_test.go:214 TestRecurringInstancesArriveExpanded` (11 lines): internal/testutil/calendarsim/simulator.go:241 fails every events.list without singleEvents=true, so all listing tests check it; the rendering is covered by calendar/calendar_test.go:165 TestEventsMergeAccountsAndCalendarsInStartOrder; high
- `mcp/service_test.go:1174 TestAListIdleForOverAnHourIsRefreshedBeforeTheTurn` (17 lines): mcp/service_test.go:1081 TestListsDueTogetherAreRefreshedTogether (turn after 61 idle minutes, counts the list requests); high
- `mcp/service_test.go:696 TestSessionExpiryIsRecovered` (18 lines): mcp/client_test.go:217 TestSessionExpiryRecoversOnce (same recovery, exactly one new initialize); medium
- `mcp/oauth/discovery_test.go:271 TestDiscoveryRunsAfreshEveryTime` (16 lines): Discover is a plain function with no package state; mcp/oauthgrant_test.go:219 TestOAuthReconnectAsksForTheScopesTheServerNowNames fails if a reconnect used old discovery; the PKCE refusal is a row of discovery_test.go:375 TestDiscoveryRefusals; medium
- `mcp/oauth/tokensource_test.go:457 TestLostResponseSurfacesLaterAsInvalidGrant` (18 lines): the rotation is the simulator's; the client side is tokensource_test.go:374 TestUnavailableRefreshKeepsTheGrantAndBacksOff row "connection closed" plus :337 TestRefreshThatLosesTheGrantAsksForAReconnect row "invalid_grant"; medium
- `web/service_test.go:583 (fix) TestWeatherForecastPicksTheQualifiedPlaceAmongNamesakes` (14 lines): web/service_test.go:906 TestWeatherPlaceQualifiersNarrowByCountryCodeAndRegion row "Bergen, Limburg, Netherlands" (a wrong country's namesake comes first); medium
- `web/service_test.go:1014 (fix) TestWeatherStreetAddressIsNotRetriedInOtherLanguages` (11 lines): web/service_test.go:556 TestWeatherForecastResolvesAStreetAddressToItsTown (last part: the street is asked once and first, the towns with the language retry); medium

#### Merge

- `gmail/client_test.go:121 TestSendStartsANewThreadUnlessTheReplyMatchesIt` (30 lines): the threading rules are the simulator's own (internal/testutil/googlesim/mailbox.go:231) and passing threadId is covered by gmail/client_test.go:69; move only 404 = ErrorNotFound and 400 = ErrorInvalid (asserted nowhere else) into gmail/client_test.go:198 TestSendNeedsTheSendScope, drop the rest; medium
- `assistantmail/poll_test.go:300 TestAReplyToThePlainAddressFollowsTheSentThread` (35 lines): into assistantmail/send_test.go:451 TestAReplyJoinsTheThreadAndItsAnswerRoutesBack; keep "counts neither skipped nor sent"; medium
- `assistantmail/poll_test.go:593 TestEverySwitchOffMakesNoGoogleRequests` (22 lines): into assistantmail/notice_test.go:442 TestMailFromWhileEverySwitchWasOffIsNotAnnouncedAfterARestart; keep the unchanged request count and the routed count; medium
- `assistantmail/poll_test.go:723 TestOtherDomainsMatchExactlyAndTheTagEndsAtTheNextPlus` (9 lines): rows in assistantmail/poll_test.go:270 TestRoutingFollowsTheTagsOnTheMailboxAddress; high
- `assistantmail/poll_test.go:735 TestAGroupWithAnUnknownCharsetStillRoutes` (7 lines): row in the same poll_test.go:270; high
- `assistantmail/triage_test.go:165 TestATriagedMessageThatNeedsNothingStaysSilent` (18 lines): into assistantmail/triage_test.go:240 TestTriageDropsIdsOutsideTheThreadsNewMail; add one more poll with an unchanged run count and an empty PendingNotice; medium
- `bus/service_test.go:793 (fix) TestAddressInAnotherTownIsNotFound` (12 lines): into bus/service_test.go:811 TestTownRuleIsNotBypassedByTheCacheOfAQueryWithoutComma; keep the wording, no-"Westfield" and negative-cache checks; medium
- `calendar/calendar_test.go:284 (fix) TestOverTheCapIsCutAtAMomentAndSaid` (16 lines): into calendar/calendar_test.go:362 TestBusyRangesArePagedWithoutSkippingEvents (same 130 events); add shown <= maximum per page; high
- `calendar/calendar_test.go:442 (fix) TestEveryCalendarFailingStillFitsTheCap` (8 lines): with calendar/calendar_test.go:470 TestManyProblemsStillFitTheCap as two rows; high
- `flights/service_test.go:58 TestFixturesReadAsTheirCases` (30 lines): into flights/tools_test.go:25 TestFlightStatusRendersEachStatusAndNamesTheSource; keep codeshare designator ZZ456 and Departed() of the diverted leg; medium
- `homeassistant/parcels_test.go:645 TestOnlyAssignedEntriesAreFetched` (14 lines): into homeassistant/parcels_test.go:201 TestUnassignedAndUnlistedEntriesAreNeverShown; add sensor.example_dhl_nl_parcel to its StateReads check; high
- `homeassistant/parcels_test.go:636 TestNaiveTimestampsAreInHomeAssistantsZone` (7 lines): into homeassistant/parcels_test.go:143 TestAccountAndNormalisedShapesBecomeParcels; add DeliveredAt of entry_gls_b:00000000002; high
- `homeassistant/parcels_test.go:820 TestAnyEntityOfAParcelEntryExposedToAssistIsWarnedAbout` (12 lines): second exposed entity in homeassistant/parcels_test.go:788 TestLiveContextListingAParcelEntityLogsOneWarning; medium
- `homeassistant/parcels_test.go:875 TestOutsideTextFromHomeAssistantIsPlainText` (10 lines): another item in homeassistant/parcels_test.go:889 TestADomainShapedNameFromHomeAssistantIsKept; medium
- `homeassistant/service_test.go:990 TestARefusedTokenOffersNothing` (6 lines): with homeassistant/service_test.go:973 TestHomeAssistantBeingDownOffersNothingWithoutFailingTheTurn as two rows; medium
- `homeassistant/service_test.go:1273 TestUnlabelledScriptIsStillProposedInAnExposedConversation` (20 lines): row (ha_water_plants, keep "Arguments: none") in homeassistant/service_test.go:1297 TestUnlabelledScriptNamedLikeAReadStaysAWrite; high
- `homeassistant/service_test.go:1322 TestScriptLabelledBothReadAndConfirmStaysAWrite` (17 lines): row (ha_empty_bins) in the same service_test.go:1297; high
- `homeassistant/service_test.go:1342 TestScriptWithBothLabelsStaysAWriteBeforeItHasAState` (9 lines): with homeassistant/service_test.go:1356 TestRenamedReadLabelNoLongerMakesAScriptARead as two rows; medium
- `mcp/client_test.go:276 TestNotFoundWithoutSessionIsNotRenewed` (13 lines): into mcp/client_test.go:575 TestStatusesMapToClasses (has the 404 row); add initialize count == 1; high
- `mcp/client_test.go:609 TestWrongCredentialIsUnauthorized` (9 lines): into mcp/client_test.go:575 (401 row); keep the exact class "unauthorized"; medium
- `mcp/service_test.go:751 TestRejectedCallIsAFixedText` (9 lines): into mcp/service_test.go:715 TestResultsAreBoundedAndErrorsAdaptable; keep "check the arguments" and no server text; medium
- `mcp/suggestions_test.go:347 TestOAuthDisconnectClearsTheProject` (12 lines): into mcp/oauthflow_test.go:689 TestOAuthDisconnectRemovesTheGrantAndRevokesIt; save a project before the disconnect and assert it is gone after; medium
- `mcp/oauth_test.go:216 TestOAuthRequestsCarryTheBearerToken` (20 lines): into mcp/oauth_test.go:241 TestOAuthUnauthorizedRefreshesOnceAndKeepsTheSession; assert the bearer on every request before the refresh, and Refreshes() == 0 before the token expires; medium
- `mcp/oauthgrant_test.go:219 TestOAuthReconnectAsksForTheScopesTheServerNowNames` (10 lines): row (ScopesSupported read, write; no challenge scopes) in mcp/oauthgrant_test.go:198 TestOAuthReconnectHoldsAChallengeToTheMaximum; medium
- `mcp/oauth/authorize_test.go:305 TestChallengeScopeBeyondTheMaximumIsRefused` (16 lines): into mcp/oauth/authorize_test.go:380 TestRequestScopes row "challenge beyond the maximum"; keep the class, the message and Excess. The path from discovery stays in mcp/oauthgrant_test.go:198; medium
- `nas/folders_test.go:21 TestFolderTreeListsFoldersOnly` (12 lines): into nas/folders_test.go:64 TestFolderTreeSkipsSystemFoldersAndSymlinks; one tree with nested folders, files, system folders and a symlink, one exact listing; high
- `nas/folders_test.go:101 TestFolderTreeIsOfferedWithoutWrites` (7 lines): into nas/service_test.go:301 TestBobSeesOnlyHisOwnRoot; replace its "5 tools" count by the exact list of names; medium
- `nas/service_test.go:766 TestSaveIntoAnExistingHomeFolder` (18 lines): into nas/service_test.go:807 TestSaveUsesTheCaseFoundOnDisk; add no "Creates the folder" and the saved content; high
- `notion/movies_test.go:244 (fix) TestNextMovieWithoutAnIDRefusesWhenNoSharedDataSourceLooksLikeTheMovieTable` (9 lines): first step of notion/movies_test.go:229 TestNextMovieFindsTheSharedMovieTableWithoutAnID, before the movie table is shared (the lookup is not cached); medium
- `notion/movies_test.go:512 TestMoviesAddRefusesATableTooLongToRead` (11 (and 1000 simulated rows) lines): one more refuse line in notion/movies_test.go:192 TestMovieWritesRefuseATableTooLongToRead; notion/movies.go:184 refuses before any movies_add logic; high
- `notion/movies_test.go:588 TestScheduleMovesADatedFilmToItsPickersNextTurnAfterTheLatestOtherDate` (11 lines): notion/movies_test.go:154 TestScheduleContinuesWeeklyFromTheLatestDateInTableOrder line 183 does the same reschedule; add "exactly one new proposal" there; high
- `notion/service_test.go:379 TestDataSourceIDIsQueriedWithoutADatabaseLookup` (18 lines): into notion/service_test.go:662 TestQueryResultsStateTheirOrder (same source and row); after its first query assert one query and no /v1/databases/ request, and keep the unknown-ID failure; high
- `places/service_test.go:410 (fix) TestDescribeNeverNamesAPointOfInterest` (6 lines): another answer in places/service_test.go:390 TestDescribeFallsBackAndHandlesEmptyAnswers, at coordinates of its own because of the cache; medium
- `web/card_test.go:410 TestWeatherCardFollowsTheWebSwitch` (7 lines): last step of web/card_test.go:144 TestWeatherCardStagesTheDayForTheTurn; the switch itself is covered by web/service_test.go:239 TestWebAccessIsOnByDefaultAndAPerUserSwitch. Keep "bob still has weather_card"; medium
- `web/card_test.go:683 TestWeatherCardPrintsWindInTheAskedUnit` (12 lines): row (wind_unit kn) in web/card_language_test.go:14 TestWeatherCardUsesTheUsersLanguageWhenTheModelGivesNone (same leg and hours); high
- `web/service_test.go:941 (fix) TestWeatherEveryQualifierPartMustMatch` (12 lines): its first half is already the "Bergen, Niedersachsen, Germany" row of web/service_test.go:906; make "Bergen, Atlantisregion, Germany" a row after the Bergen one in web/service_test.go:858 TestWeatherPlaceQualifiersMustMatch and keep the 100/10 candidate counts; medium
- `web/service_test.go:960 (fix) TestWeatherQualifierLookupNeedsTheAreasOwnName` (5 lines): row in the same web/service_test.go:858; high

#### Rewrite

- `calendar/anchor_integration_test.go:316 TestAReminderBeforeAnEventFollowsTheEventAndFiresOnce, :371 TestACancelledEventFinishesTheReminderWithOneLine, :454 TestAMatchedEventMovedAfterItsRunIsNotRunAgain` (0 lines): 50 ms sleeps (4, 1 and 3) stand for "nothing happened"; wait for an idle signal instead; high
- `homeassistant/parcels_test.go:758 TestParallelReadsAndListsShareOneRead` (0 lines): never asserts that the read is shared; compare the StateReads count with one read's; high
- `homeassistant/service_test.go:719 TestConfirmationFailsWhenTheLabelWasRemovedMeanwhile` (0 lines): ignores `found` from pending(), so it passes with no proposal; assert the proposal exists and ends Failed; high
- `mcp/oauth/exchange_test.go:412 TestRecordedClientAuthenticatesTheRefreshAndRevocation` (0 lines): the name promises a refresh but only Revoke runs; add a real refresh with a client secret (see gaps); high
- `web/service_test.go:969 TestWeatherQualifierLookupSharesOneLimit, :1027 TestWeatherLanguageRetryThatFailsKeepsTheEnglishAnswer` (0 lines): serial tests that wait out the real 5 s lookupTimeout (web/weather.go:38), about 10 s in total; make the limit configurable for tests; medium
- `mcp/oauth/exchange_test.go:86 TestTokenEndpointFailures (not listed)` (0 lines): a 500 ms deadline covers all ten rows though only "hanging" needs it; on a loaded machine other rows can fail with the wrong class; medium
- `assistantmail/routine_test.go:641 TestARoutineReplyWhoseSendTimedOutIsReportedAsMaybeSent` (0 lines): a real 300 ms deadline must cover every read before the send; cancel when the send arrives, like `expiring` in mcp/writes_test.go:415; medium
- `mcp/service_test.go:1081 TestListsDueTogetherAreRefreshedTogether` (0 lines): wall-clock limit of 5 x 300 ms; hold all eight lists with HoldOn and wait until all have arrived; medium
- `mcp/service_test.go:1303 TestDisconnectWaitsForTheCallInFlight` (0 lines): "did not return within 300 ms" costs 300 ms on each run and proves little; medium

### Other packages and simulators

Paths are relative to `internal`.

#### Delete

- `weekday/weekday_test.go:29 TestDescribe` (17 lines): weekday/language_test.go:10 TestDescribeForReadsInTheContextsLanguage; normalising by TestNormalize; high
- `wiring/flights_integration_test.go:560 TestFlightTrackingSaysOnceWhenItCannotCheck` (11 lines): :847 TestFlightTrackingSaysItCannotCheckByTime (same single message; only the outage start differs, D-6h against D-100m); medium
- `approval/direct_test.go:181 TestCardWhoseRecordingFailsStaysUnrecorded` (27 lines): :274 TestSplitBundleWhoseSecondPartFailsToRecordIsResentFromThatPart (lost: MessageID==0 is only implied there); medium
- `routes/language_integration_test.go:132 TestRouteEnglishTextsStayTheSame` (21 lines): routes/routes_integration_test.go:561 TestRouteUpdatesShowOnlyWhatChanges (summaries) and language_integration_test.go:105 (undo text); lost: UserText equals Text for English; medium
- `runtime/pi/model_test.go:72 TestResumedSessionIsGivenTheFlagsAgain` (22 lines): runtime/pi/model_test.go TestEveryRunNamesModelAndEffort (near line 31); lost: the resumed-session case itself; medium
- `judgment/client_test.go:200 TestHintQuestionGivesTheTabRequestAsAnExample` (27 lines): pins instruction wording; answer path is in conversation/hint_integration_test.go:248; lost: criteria carry the tool description (move it if wanted); medium
- `testutil/oauthsim/simulator_test.go:332 TestDiscoveryVariants` (38 lines): connectors/mcp/oauth/discovery_test.go:288 TestMetadataOrder, :159 TestDiscoveryFindsTheProtectedResourceMetadata; high
- `testutil/oauthsim/simulator_test.go:440 TestTokenFaults` (35 lines): connectors/mcp/oauth/exchange_test.go:86 TestTokenEndpointFailures, :256 TestLowercaseBearerIsAccepted; tokensource_test.go:374 (Retry-After); high
- `testutil/oauthsim/simulator_test.go:475 TestTokenEndpointHangsAndHangsUp` (33 lines): connectors/mcp/oauth/tokensource_test.go:374 TestUnavailableRefreshKeepsTheGrantAndBacksOff, :457 TestLostResponseSurfacesLaterAsInvalidGrant; high
- `testutil/oauthsim/simulator_test.go:508 TestTokenResponseOptions` (19 lines): connectors/mcp/oauth/exchange_test.go:21 and :72, tokensource_test.go:322, connectors/mcp/oauth_test.go:241; SetAccessTokenLifetime (testutil/oauthsim/token.go:123) has no other caller, so remove the setter too; medium
- `testutil/oauthsim/simulator_test.go:527 TestRevocation` (39 lines): connectors/mcp/oauth/exchange_test.go:218 TestRevocationFailuresAreClasses, :132, :21; lost: an unknown token answers 200; medium
- `testutil/oauthsim/simulator_test.go:643 TestCertificateAuthorityVerifiesTheServer` (25 lines): the TLS connector tests trust this CA (e.g. discovery_test.go:56 ExtraRoots) and fail if it is wrong; the last check tests Go's own TLS; medium
- `testutil/mcpsim/oauth_test.go:119 TestProtectedResourceMetadataVariants, with helper list` (79 lines): connectors/mcp/oauth/discovery_test.go:159, :330 TestDiscoveryFailures, :375 TestDiscoveryRefusals; medium
- `testutil/mcpsim/oauth_test.go:37 TestOAuthChallenges` (32 lines): connectors/mcp/oauth/discovery_test.go:159 (header URL and scope), connectors/mcp/oauth_test.go:241 (rejected token); lost: exact header text; medium
- `testutil/placessim/simulator_test.go:54 TestDescribeUsesSeededReverseGeocode` (9 lines): eval/fakes_test.go:148 TestPlacesReverseGeocodingReadsThePlacesSearchFake (same address; contains instead of equals); high
- `testutil/nssim/simulator_test.go:104 TestValidateRejectsUnknownFields` (8 lines): eval/fakes_test.go:168 TestNewSectionsRejectBadSeeds (trains row has an unknown field); the valid seed is parsed by nssim :65; high

#### Merge

- `testutil/{bussim:117, flightssim:84, grafanasim:96, pagesim:74, placessim:76, weathersim:91} TestValidateRejectsUnknownFields` (42 lines): one row each in eval/fakes_test.go:168 TestNewSectionsRejectBadSeeds, which calls the same Validate through the registry; keep the bad seeds, including the nested one from pagesim; medium
- `wiring/flights_integration_test.go:601 TestFlightTrackingDropsSlotsWhenTheBudgetIsShort` (13 lines): row {10, {-38*60, -180, -60, -15, landed}} in :863 TestFlightTrackingDropsSlotsInOrder; high
- `wiring/flights_integration_test.go:505 TestFlightTrackingStopsAfterACancellation` (11 lines): into :820 TestFlightTrackingTellsAGateAndACancellationWithinAQuarterHour: walk to arrival+1h, last lookup must stay D-30; high
- `config/assistant_test.go:89 TestAssistantMailNeedsADisplayNameOrAnAssistantName` (9 lines): same input as row "display name empty" in config/assistantmail_test.go TestAssistantMailRejectsInvalidSettings; set its want to "HOME_AGENT_ASSISTANT_NAME set"; high
- `modelcatalog/modelcatalog_test.go:291 TestFallbackOffersTheUnionOfEffortsForOneModel` (12 lines): into :250 TestFallbackOffersOnlyTheDefaults (list efforts high before low, add the Supports checks); high
- `integration/credentials_test.go:40 TestWrittenKeyReadsAsKeyAndNeverAsGrant` (14 lines): into :113 TestSwitchingKindReplacesTheRecord; must add that Read returns new-key at the end; high
- `tools/broker_test.go:572 TestScreeningFailureLeavesTheResultUnchanged` (10 lines): table (status, score) with :561 TestCleanScreenedResultIsUnchanged; high
- `conversation/hint_integration_test.go:305 TestToolHintIgnoresNamesTheTurnDoesNotOffer` (6 lines): row in :248 TestToolHintIsPrependedOnlyForConfidentOfferedChoice, with its own tool list; high
- `httpretry/httpretry_test.go:140 TestFirstSuccessIsNotRecorded` (12 lines): table 200/404 with :260 TestOtherStatusesAreReturned; high
- `watch/agent_test.go:130 TestLinkLinesKeepAnEntryWhoseTitleIsNotText` (9 lines): malformed-entries step in watch/agent_integration_test.go:578; add null, missing and array titles and a non-text url; medium
- `runtime/pi/groups_test.go:120 TestSetWithoutGroupsRunsAsBeforeGroupsExisted` (15 lines): table with :99 TestUnattendedRunsDeclareEveryToolDirectly; medium
- `runtime/pi/usage_test.go:150 TestAssistantMessageWithoutUsageCountsTheCallOnly` (12 lines): table with :119 TestAssistantMessagesRecordModelCallsAndTokens; medium
- `testutil/bussim/simulator_test.go:82 TestTripUsesSeededGeocodeAndPlan` (6 lines): into :89 TestTripGeocodesOnlyInTheNamedTown; keep one address without a town; medium
- `testutil/oauthsim/simulator_test.go:623 TestClientMetadataDocument` (16 lines): only the refusal of a document naming another client ID protects something: make it a row of :304 TestAuthorizeRefusesUnknownClientsWithoutRedirecting; serving is covered by connectors/mcp/oauth/discovery_test.go:572; high

#### Rewrite

- `testutil/oauthsim/simulator_test.go:370 TestHostileMetadataIsServedAsConfigured` (55 lines): keep only the proof that OtherPort requests are recorded: without it discovery_test.go:375 TestDiscoveryRefusals could pass blindly; the rest is covered there and at :159; high
- `testutil/oauthsim/simulator_test.go:572 TestRegistration` (35 lines): keep only the two refused bodies (no auth method none, no redirect_uris) and the forgotten client; the rest is in connectors/mcp/oauth/register_test.go:77, :176, :261; high
- `testutil/oauthsim/simulator_test.go:241 TestAuthorizeRedirects` (15 lines): drop iss/denied/approved rows (connectors/mcp/oauth/authorize_test.go:131, :208, :267); keep refusals of missing or plain PKCE, no state, no or wrong resource; medium
- `testutil/oauthsim/simulator_test.go:104 TestCodeExchangeChecksTheVerifierResourceAndRedirect` (8 lines): 24 subtests: drop the TLS/issuer-path variants, keep every refusal and the reused code; medium
- `chatgpt/usage_test.go:230 TestUsageTimesOutOnSlowBackend, :246 TestUsageTimeoutIncludesCredentialRefresh` (0 lines): each waits a real 2 s and fails above 3 s, so a loaded machine breaks them; make the timeout injectable, drop the elapsed check; high
- `runtime/pi/runtime_test.go:402 TestActionableProviderFailuresEndTheTurn` (3 lines): drop "elapsed > 3s"; AbortReceived already proves it; medium
- `prompt/triage_test.go:8 TestMailTriageNamesTheNewMailAndKeepsTheReplyStrict` (8 lines): hand-pinned wording fragments; use checkGolden like the rest of the package; medium
- `approval/language_test.go:384 TestSummaryRoomCoversTheLongestSuspicionLine` (3 lines): drop the last check (a constant against its own text); high
- `intake/language_integration_test.go:175 TestInboxCheckCardAndReportReadInRussian` (3 lines): drop the InboxHeading constant check; high
