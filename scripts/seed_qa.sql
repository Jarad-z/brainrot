-- Seed fake data for the QA test account (qa@brainrot.local).
-- Idempotency: keys off deterministic slugs/handles. Re-running won't duplicate
-- workspaces/agents/runtimes/projects, but task_cards/messages will accumulate.
-- If you want a clean reseed: DELETE rows for QA user first (see bottom of file).

\set ON_ERROR_STOP on

BEGIN;

DO $seed$
DECLARE
    qa_id        uuid;
    ws1_id       uuid;
    ws2_id       uuid;
    rt1_id       uuid;
    rt2_id       uuid;
    proj_id      uuid;
    task_id      uuid;
    msg_id       uuid;
    run_id       uuid;
    agent_ids    uuid[];
    ws_ids       uuid[];
    proj_ids     uuid[];
    proj_names   text[];
    task_titles  text[];
    user_lines   text[];
    agent_lines  text[];
    i            int;
    j            int;
    k            int;
    n_tasks      int;
    n_msgs       int;
    base_ts      timestamptz;
    ag_id        uuid;
    status_txt   text;
    is_done      bool;
BEGIN
    SELECT id INTO qa_id FROM app_user WHERE email = 'qa@brainrot.local';
    IF qa_id IS NULL THEN
        RAISE EXCEPTION 'QA user not found';
    END IF;

    ----------------------------------------------------------------
    -- Workspaces (keep existing qa-ws, add one more)
    ----------------------------------------------------------------
    SELECT id INTO ws1_id FROM workspace WHERE slug = 'qa-ws';
    IF ws1_id IS NULL THEN
        INSERT INTO workspace (name, slug, owner_id)
        VALUES ('QA Workspace', 'qa-ws', qa_id)
        RETURNING id INTO ws1_id;
        INSERT INTO workspace_member (workspace_id, user_id, role)
        VALUES (ws1_id, qa_id, 'owner');
    END IF;

    SELECT id INTO ws2_id FROM workspace WHERE slug = 'qa-playground';
    IF ws2_id IS NULL THEN
        INSERT INTO workspace (name, slug, owner_id)
        VALUES ('QA Playground', 'qa-playground', qa_id)
        RETURNING id INTO ws2_id;
        INSERT INTO workspace_member (workspace_id, user_id, role)
        VALUES (ws2_id, qa_id, 'owner');
    END IF;

    ws_ids := ARRAY[ws1_id, ws2_id];

    ----------------------------------------------------------------
    -- For each workspace: runtime + 3 agents + 3 projects + tasks + msgs
    ----------------------------------------------------------------
    FOREACH ws1_id IN ARRAY ws_ids LOOP
        -- runtime
        SELECT id INTO rt1_id FROM agent_runtime
         WHERE workspace_id = ws1_id AND name = 'qa-daemon-01';
        IF rt1_id IS NULL THEN
            INSERT INTO agent_runtime
                (workspace_id, name, host, os, arch, secret_hash, capacity,
                 online, last_heartbeat)
            VALUES
                (ws1_id, 'qa-daemon-01', 'qa-dev-mac', 'darwin', 'arm64',
                 'deadbeef-not-a-real-hash', 4, true, now())
            RETURNING id INTO rt1_id;
        END IF;

        -- second runtime, offline, just so list shows multiple
        SELECT id INTO rt2_id FROM agent_runtime
         WHERE workspace_id = ws1_id AND name = 'qa-daemon-02';
        IF rt2_id IS NULL THEN
            INSERT INTO agent_runtime
                (workspace_id, name, host, os, arch, secret_hash, capacity,
                 online, last_heartbeat)
            VALUES
                (ws1_id, 'qa-daemon-02', 'qa-laptop', 'linux', 'amd64',
                 'beefcafe-not-a-real-hash', 2, false, now() - interval '2 hours')
            RETURNING id INTO rt2_id;
        END IF;

        -- agents
        agent_ids := ARRAY[]::uuid[];
        FOR i IN 1..3 LOOP
            DECLARE
                h text := (ARRAY['writer','coder','reviewer'])[i];
                nm text := (ARRAY['Writer','Coder','Reviewer'])[i];
                desc_ text := (ARRAY[
                    'Drafts marketing copy and docs.',
                    'Implements features end to end.',
                    'Reviews diffs for correctness and style.'])[i];
                instr text := (ARRAY[
                    'You are a senior copywriter. Be concise.',
                    'You are a staff engineer. Prefer minimal diffs.',
                    'You are a strict reviewer. Cite line numbers.'])[i];
                aid uuid;
            BEGIN
                SELECT id INTO aid FROM agent
                 WHERE workspace_id = ws1_id AND handle = h;
                IF aid IS NULL THEN
                    INSERT INTO agent
                        (workspace_id, runtime_id, handle, name, description,
                         instructions, model)
                    VALUES
                        (ws1_id, rt1_id, h, nm, desc_, instr, 'claude-opus-4-7')
                    RETURNING id INTO aid;
                END IF;
                agent_ids := agent_ids || aid;
            END;
        END LOOP;

        -- projects: ensure 3 per workspace
        proj_names := ARRAY['Launch Plan', 'Bugfix Sprint', 'Q3 Research'];
        proj_ids := ARRAY[]::uuid[];
        FOR i IN 1..3 LOOP
            SELECT id INTO proj_id FROM project
             WHERE workspace_id = ws1_id AND name = proj_names[i];
            IF proj_id IS NULL THEN
                INSERT INTO project
                    (workspace_id, name, description, created_by)
                VALUES
                    (ws1_id, proj_names[i],
                     (ARRAY[
                        'Coordinate the v2 launch — site, blog, email.',
                        'Burn down the open bug backlog before freeze.',
                        'Investigate ingestion pipeline regressions.'])[i],
                     qa_id)
                RETURNING id INTO proj_id;
            END IF;
            proj_ids := proj_ids || proj_id;
        END LOOP;

        ------------------------------------------------------------
        -- Per project: 5-8 task cards, each with 8-15 messages
        ------------------------------------------------------------
        FOR i IN 1..array_length(proj_ids, 1) LOOP
            proj_id := proj_ids[i];
            task_titles := ARRAY[
                'Write press release',
                'Draft launch email',
                'Schedule social posts',
                'Fix login redirect bug',
                'Add password reset flow',
                'Investigate slow query',
                'Update changelog',
                'Migrate ingestion to v2 schema'];
            n_tasks := 5 + (i % 4);  -- 5..8

            FOR j IN 1..n_tasks LOOP
                is_done := (j % 4 = 0);
                status_txt := CASE WHEN is_done THEN 'done' ELSE 'open' END;

                INSERT INTO task_card
                    (project_id, title, summary, status, sort_order,
                     created_by, created_at, done_at)
                VALUES
                    (proj_id,
                     task_titles[1 + ((j - 1) % array_length(task_titles, 1))]
                       || ' (#' || j || ')',
                     'Auto-seeded task for QA frontend demo. Replace with real work.',
                     status_txt,
                     j * 10.0,
                     qa_id,
                     now() - ((30 - j) || ' minutes')::interval,
                     CASE WHEN is_done THEN now() - ((20 - j) || ' minutes')::interval ELSE NULL END)
                RETURNING id INTO task_id;

                ----------------------------------------------------
                -- Messages: alternate user / agent
                ----------------------------------------------------
                n_msgs := 8 + ((i + j) % 8);  -- 8..15
                base_ts := now() - ((30 - j) || ' minutes')::interval;

                user_lines := ARRAY[
                    '@writer please draft a short version of this.',
                    'Looks good — can you trim two sentences?',
                    'Let''s try a friendlier tone.',
                    '@coder fix the off-by-one in pagination.',
                    'Add a test for the empty-list case.',
                    '@reviewer take a look when you have a sec.',
                    'Approve if it''s green on CI.',
                    'Block on this, please — design wants a copy change.'];
                agent_lines := ARRAY[
                    'Here''s a tighter draft. Cut filler and led with the value prop.',
                    'Pushed the fix on branch qa/seed-demo. Tests green locally.',
                    'Reviewed. Two nits inline, otherwise LGTM.',
                    'Running the e2e suite now; will report back in ~3 min.',
                    'Found the regression: introduced in 8f12ac3, easy to revert.',
                    'Drafted three variants. Tagging design for a pick.',
                    'Done. Marking task complete.'];

                -- run row (the active one for first agent)
                ag_id := agent_ids[1];
                INSERT INTO agent_task_queue
                    (workspace_id, task_card_id, agent_id, runtime_id,
                     agent_snapshot, status, started_at, finished_at,
                     created_at)
                VALUES
                    (ws1_id, task_id, ag_id, rt1_id,
                     jsonb_build_object('handle','writer','name','Writer'),
                     CASE WHEN is_done THEN 'done' ELSE 'done' END,
                     base_ts + interval '1 minute',
                     base_ts + interval '5 minute',
                     base_ts + interval '30 seconds')
                RETURNING id INTO run_id;

                FOR k IN 1..n_msgs LOOP
                    IF k % 2 = 1 THEN
                        -- user message
                        INSERT INTO message
                            (task_card_id, role, author_user_id, content,
                             metadata, created_at)
                        VALUES
                            (task_id, 'user', qa_id,
                             jsonb_build_object(
                                'text', user_lines[1 + ((k + j) % array_length(user_lines, 1))],
                                'mentions', jsonb_build_array(agent_ids[1])),
                             '{}'::jsonb,
                             base_ts + (k || ' minutes')::interval);
                    ELSE
                        -- agent message
                        INSERT INTO message
                            (task_card_id, role, author_agent_id, content,
                             task_run_id, seq, metadata, created_at)
                        VALUES
                            (task_id, 'agent', agent_ids[1],
                             jsonb_build_object(
                                'type','assistant_text',
                                'payload', jsonb_build_object(
                                    'text', agent_lines[1 + ((k + j) % array_length(agent_lines, 1))])::text),
                             run_id,
                             k,
                             '{}'::jsonb,
                             base_ts + (k || ' minutes')::interval + interval '15 seconds');
                    END IF;
                END LOOP;

                -- One pending approval per project's first task (for badge demos)
                IF j = 1 THEN
                    INSERT INTO approval_request
                        (run_id, task_card_id, tool_name, tool_input,
                         status, created_at, expires_at)
                    VALUES
                        (run_id, task_id, 'Bash',
                         jsonb_build_object('command','rm -rf node_modules && npm ci',
                                            'description','Reinstall deps'),
                         'pending',
                         now() - interval '5 minutes',
                         now() + interval '55 minutes');
                END IF;

                -- One approved approval per project's second task
                IF j = 2 THEN
                    INSERT INTO approval_request
                        (run_id, task_card_id, tool_name, tool_input,
                         status, decided_by, decided_at, decision_note,
                         created_at, expires_at)
                    VALUES
                        (run_id, task_id, 'Edit',
                         jsonb_build_object('file_path','/repo/README.md',
                                            'old_string','TODO',
                                            'new_string','Done'),
                         'approved', qa_id, now() - interval '10 minutes',
                         'LGTM',
                         now() - interval '20 minutes',
                         now() + interval '40 minutes');
                END IF;

                -- An artifact for done tasks
                IF is_done THEN
                    INSERT INTO artifact
                        (project_id, task_card_id, task_run_id, filename,
                         mime_type, size_bytes, blob_key, sha256, source)
                    VALUES
                        (proj_id, task_id, run_id,
                         'output-' || substring(task_id::text from 1 for 8) || '.md',
                         'text/markdown', 4096,
                         'seed/' || task_id::text || '.md',
                         'deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef',
                         'auto');
                END IF;
            END LOOP;

            -- a couple of project-level assets
            INSERT INTO asset
                (project_id, filename, mime_type, size_bytes, blob_key,
                 sha256, uploaded_by)
            SELECT proj_id, fn, 'application/pdf', 12345,
                   'seed/' || proj_id::text || '/' || fn,
                   'cafebabecafebabecafebabecafebabecafebabecafebabecafebabecafebabe',
                   qa_id
              FROM unnest(ARRAY['brief.pdf','spec-v1.pdf']) AS fn
             WHERE NOT EXISTS (
                 SELECT 1 FROM asset a
                  WHERE a.project_id = proj_id AND a.filename = fn);
        END LOOP;
    END LOOP;

    RAISE NOTICE 'seed done for user %', qa_id;
END
$seed$;

COMMIT;

-- ====================================================================
-- Wipe block (commented). Uncomment + run alone to reseed cleanly.
-- ====================================================================
-- BEGIN;
-- DELETE FROM workspace WHERE owner_id = (SELECT id FROM app_user WHERE email='qa@brainrot.local');
-- COMMIT;
