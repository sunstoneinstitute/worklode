BEGIN;

ALTER TABLE decisions DROP CONSTRAINT decisions_task_id_fkey,
    ADD CONSTRAINT decisions_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id);
ALTER TABLE deliverables DROP CONSTRAINT deliverables_milestone_id_fkey,
    ADD CONSTRAINT deliverables_milestone_id_fkey FOREIGN KEY (milestone_id) REFERENCES milestones(id) ON DELETE SET NULL;
ALTER TABLE docs DROP CONSTRAINT docs_generated_by_task_fkey,
    ADD CONSTRAINT docs_generated_by_task_fkey FOREIGN KEY (generated_by_task) REFERENCES tasks(id);
ALTER TABLE index_chunks DROP CONSTRAINT index_chunks_task_id_fkey,
    ADD CONSTRAINT index_chunks_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE;
ALTER TABLE leases DROP CONSTRAINT leases_task_id_fkey,
    ADD CONSTRAINT leases_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE RESTRICT;
ALTER TABLE github_pull_requests DROP CONSTRAINT github_pull_requests_task_id_fkey,
    ADD CONSTRAINT github_pull_requests_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE RESTRICT;
ALTER TABLE task_activity DROP CONSTRAINT task_activity_task_id_fkey,
    ADD CONSTRAINT task_activity_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE;
ALTER TABLE task_blobs DROP CONSTRAINT task_blobs_task_id_fkey,
    ADD CONSTRAINT task_blobs_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE;
ALTER TABLE task_commits DROP CONSTRAINT task_commits_task_id_fkey,
    ADD CONSTRAINT task_commits_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE;
ALTER TABLE task_edges DROP CONSTRAINT task_edges_from_task_fkey,
    ADD CONSTRAINT task_edges_from_task_fkey FOREIGN KEY (from_task) REFERENCES tasks(id) ON DELETE RESTRICT;
ALTER TABLE task_edges DROP CONSTRAINT task_edges_to_task_fkey,
    ADD CONSTRAINT task_edges_to_task_fkey FOREIGN KEY (to_task) REFERENCES tasks(id) ON DELETE RESTRICT;
ALTER TABLE task_governed_by DROP CONSTRAINT task_governed_by_task_id_fkey,
    ADD CONSTRAINT task_governed_by_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE;
ALTER TABLE task_instructions DROP CONSTRAINT task_instructions_task_id_fkey,
    ADD CONSTRAINT task_instructions_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE;
ALTER TABLE tasks DROP CONSTRAINT tasks_milestone_id_fkey,
    ADD CONSTRAINT tasks_milestone_id_fkey FOREIGN KEY (milestone_id) REFERENCES milestones(id) ON DELETE SET NULL;
ALTER TABLE tokens DROP CONSTRAINT tokens_task_id_fkey,
    ADD CONSTRAINT tokens_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE;
ALTER TABLE ideas DROP CONSTRAINT ideas_task_fkey,
    ADD CONSTRAINT ideas_task_fkey FOREIGN KEY (task) REFERENCES tasks(id);
ALTER TABLE reviews DROP CONSTRAINT reviews_task_id_fkey,
    ADD CONSTRAINT reviews_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id);
ALTER TABLE task_reviewers DROP CONSTRAINT task_reviewers_task_id_fkey,
    ADD CONSTRAINT task_reviewers_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE;
ALTER TABLE review_threads DROP CONSTRAINT review_threads_raised_by_task_fkey,
    ADD CONSTRAINT review_threads_raised_by_task_fkey FOREIGN KEY (raised_by_task) REFERENCES tasks(id);
ALTER TABLE review_threads DROP CONSTRAINT review_threads_task_id_fkey,
    ADD CONSTRAINT review_threads_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id);

DROP TABLE ref_aliases;

COMMIT;
