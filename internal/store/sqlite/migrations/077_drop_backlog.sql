-- The built-in backlog moved to each user's own task board (plan 0181); its rows were exported
-- before this migration ran.
DROP INDEX backlog_items_principal_idx;
DROP TABLE backlog_items;
