CREATE TABLE storewire_answers(
  call blob not null primary key check(length(call) = 32),
  expires_at integer not null,
  credential blob not null check(length(credential) = 32),
  request blob not null check(length(request) = 32),
  status integer not null,
  code text not null,
  run_id text not null,
  content_type text not null,
  etag text not null,
  location text not null,
  retry_after_ms integer not null,
  body blob not null
) strict;
CREATE INDEX storewire_answers_expires on storewire_answers(expires_at);
