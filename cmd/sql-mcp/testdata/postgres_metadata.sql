-- Run only in a disposable PostgreSQL database owned by verifier.
CREATE ROLE reader LOGIN;
CREATE ROLE usage_only LOGIN;
CREATE ROLE partial_access LOGIN;
CREATE SCHEMA sales;
CREATE TABLE public.items (
    public_id integer PRIMARY KEY,
    description text,
    amount numeric DEFAULT 0
);
CREATE TABLE sales.items (
    sales_id integer PRIMARY KEY,
    status text DEFAULT 'open',
    quantity integer
);
-- A dropped attribute must not appear in a table description.
ALTER TABLE sales.items ADD COLUMN dropped text;
ALTER TABLE sales.items DROP COLUMN dropped;
CREATE TABLE sales."Report.Items" (report_id integer PRIMARY KEY, name text);
CREATE VIEW sales.summary AS SELECT sales_id, status FROM sales.items;
CREATE DOMAIN public.required_int AS integer NOT NULL;
CREATE TABLE public.advanced_meta (
    id public.required_int,
    base integer DEFAULT 3,
    computed integer GENERATED ALWAYS AS (base * 2) STORED
);
GRANT USAGE ON SCHEMA public, sales TO reader, usage_only, partial_access;
GRANT SELECT ON ALL TABLES IN SCHEMA public, sales TO reader;
GRANT SELECT (sales_id) ON sales.items TO partial_access;
GRANT SELECT (public_id) ON public.items TO partial_access;
