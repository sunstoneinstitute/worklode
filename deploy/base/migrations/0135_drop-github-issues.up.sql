-- The GitHub issue inbox (`lode inbox`) is removed (WL-1533); nothing else
-- reads github_issues, and the issues webhook no longer writes it.
DROP TABLE github_issues;
