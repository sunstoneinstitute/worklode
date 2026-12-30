-- Task activity is read from ClickHouse (WL-REQ-1234). Nothing writes or
-- reads this table any more.
DROP TABLE task_activity;
