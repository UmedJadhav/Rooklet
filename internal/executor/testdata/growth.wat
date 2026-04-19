;; memoryDenialModule in supervisor_linux_test.go encodes this tiny module
;; directly, including signed LEB128 1024 as 0x80 0x08. No guest compiler is needed.
;; Under the executor's host limit 1024 pages, growth from 1 to 1025 is denied.
;; Under a counterfactual 2048-page host limit it succeeds and does NOT trap.
(module
  (memory 1)
  (func (export "_start")
    i32.const 1024
    memory.grow
    i32.const -1
    i32.eq
    if
      unreachable
    end))
