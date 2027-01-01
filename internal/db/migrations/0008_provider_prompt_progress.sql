-- Ask llama.cpp for prompt processing progress (return_progress; off by default).
ALTER TABLE providers ADD COLUMN prompt_progress INTEGER NOT NULL DEFAULT 0;
