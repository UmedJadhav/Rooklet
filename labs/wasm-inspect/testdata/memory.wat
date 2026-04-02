(module
  (memory (export "memory") 1 2)
  (data (i32.const 0) "ABCD")
  (func (export "load") (param i32) (result i32) local.get 0 i32.load)
  (func (export "offset") (param i32) (result i32) local.get 0 i32.load offset=4)
  (func (export "store") (param i32 i32) local.get 0 local.get 1 i32.store)
  (func (export "size") (result i32) memory.size)
  (func (export "grow") (param i32) (result i32) local.get 0 memory.grow))
