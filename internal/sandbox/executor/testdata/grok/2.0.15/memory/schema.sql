-- Grok Build 2.0.15's memory-v2 databases, as sqlite_master holds them (measured: a session with memory on).
-- A workspace scope's <scope>/memory_state.sqlite:

CREATE TABLE capture_jobs (
            job_id TEXT PRIMARY KEY,
            session_id TEXT NOT NULL REFERENCES capture_sessions(session_id),
            from_turn INTEGER NOT NULL,
            through_turn INTEGER NOT NULL,
            source_prompt_index INTEGER NOT NULL DEFAULT 0,
            status TEXT NOT NULL CHECK(status IN ('pending','running','completed','failed')),
            lease_owner TEXT,
            lease_expires_at INTEGER,
            attempt INTEGER NOT NULL DEFAULT 0,
            last_error TEXT,
            UNIQUE(session_id, from_turn, through_turn)
        );
CREATE TABLE capture_observation_files (
            job_id TEXT NOT NULL REFERENCES capture_outcomes(job_id),
            ordinal INTEGER NOT NULL,
            path TEXT NOT NULL UNIQUE,
            content_hash TEXT NOT NULL,
            PRIMARY KEY(job_id, ordinal)
        );
CREATE TABLE capture_outcomes (
            job_id TEXT PRIMARY KEY REFERENCES capture_jobs(job_id),
            outcome_kind TEXT NOT NULL CHECK(outcome_kind IN ('observations','noop')),
            outcome_hash TEXT NOT NULL,
            committed_at INTEGER NOT NULL
        );
CREATE TABLE capture_sessions (
            session_id TEXT PRIMARY KEY,
            safe_session TEXT NOT NULL UNIQUE,
            requested_cursor INTEGER NOT NULL DEFAULT 0 CHECK(requested_cursor >= 0),
            captured_cursor INTEGER NOT NULL DEFAULT 0 CHECK(captured_cursor >= 0),
            indexed_cursor INTEGER NOT NULL DEFAULT 0 CHECK(indexed_cursor >= 0)
        );
CREATE TABLE capture_visibility (
            job_id TEXT PRIMARY KEY,
            is_exposed INTEGER NOT NULL CHECK(is_exposed IN (0, 1))
        );
CREATE TABLE consolidation_archives (
            source_path TEXT PRIMARY KEY,
            operation_id TEXT NOT NULL,
            archive_path TEXT NOT NULL UNIQUE,
            content_hash TEXT NOT NULL
        );
CREATE TABLE consolidation_claim_items (
            operation_id TEXT NOT NULL REFERENCES consolidation_operations(operation_id),
            source_path TEXT NOT NULL,
            content_hash TEXT NOT NULL,
            PRIMARY KEY(operation_id, source_path)
        );
CREATE TABLE consolidation_lock (
            singleton INTEGER PRIMARY KEY CHECK(singleton = 1),
            owner TEXT,
            expires_at INTEGER,
            generation INTEGER NOT NULL DEFAULT 0
        );
CREATE TABLE consolidation_operations (
            operation_id TEXT PRIMARY KEY,
            status TEXT NOT NULL CHECK(status IN (
                'claimed','planned','topics_written','archived','completed','failed'
            )),
            owner TEXT NOT NULL,
            generation INTEGER NOT NULL,
            created_at INTEGER NOT NULL,
            completed_at INTEGER,
            plan_hash TEXT,
            last_error TEXT
        );
CREATE TABLE memory_v2_audit (
            event_id TEXT PRIMARY KEY,
            action TEXT NOT NULL CHECK(action = 'forget'),
            target_kind TEXT NOT NULL CHECK(target_kind IN ('observation','topic')),
            target_id TEXT NOT NULL,
            created_at INTEGER NOT NULL,
            reason TEXT NOT NULL CHECK(reason IN ('user_request','privacy','incorrect','obsolete'))
        );
CREATE TABLE memory_v2_hidden_observations (
            relative_path TEXT PRIMARY KEY
        );
CREATE TABLE memory_v2_quarantined_paths (
            relative_path TEXT PRIMARY KEY,
            reason TEXT NOT NULL CHECK(reason IN (
                'committed_hash_mismatch','tombstone_mismatch'
            )),
            expected_hash TEXT,
            observed_hash TEXT,
            quarantined_at INTEGER NOT NULL
        );
CREATE TABLE memory_v2_shadow_evaluations (
            source_path TEXT PRIMARY KEY,
            operation_id TEXT NOT NULL,
            evaluated_at INTEGER NOT NULL
        );
CREATE TABLE memory_v2_terminal_capture_failures (
            job_id TEXT PRIMARY KEY
        );
CREATE TABLE memory_v2_tombstones (
            tombstone_id TEXT PRIMARY KEY,
            target_kind TEXT NOT NULL CHECK(target_kind IN ('observation','topic')),
            relative_path TEXT NOT NULL UNIQUE,
            provenance_hash TEXT NOT NULL,
            created_at INTEGER NOT NULL,
            reason TEXT NOT NULL CHECK(reason IN ('user_request','privacy','incorrect','obsolete'))
        );
CREATE TABLE memory_v2_topic_reads (
    relative_path TEXT PRIMARY KEY,
    read_count INTEGER NOT NULL,
    last_read_at INTEGER NOT NULL
);
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE v2_archive_retention (
            source_path TEXT PRIMARY KEY,
            archived_at INTEGER NOT NULL
        );
CREATE TABLE v2_job_retention (
            job_id TEXT PRIMARY KEY,
            terminal_at INTEGER NOT NULL
        );
CREATE INDEX consolidation_archives_source_path_normalized
            ON consolidation_archives(REPLACE(source_path, char(92), '/'));
-- meta: [('schema_version', '4'), ('capture_revision', '1'), ('v2_dream_trigger_pending', '0')]

-- The global scope's global/memory_state.sqlite:

CREATE TABLE memory_v2_topic_reads (
    relative_path TEXT PRIMARY KEY,
    read_count INTEGER NOT NULL,
    last_read_at INTEGER NOT NULL
);
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
-- meta: [('schema_version', '1')]
