-- Why an approval was decided the way it was (WL-REQ-1847), apart from the
-- impact note in the note column.
ALTER TABLE approvals ADD COLUMN decision_note text;
