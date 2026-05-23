-- Eliminar tablas si ya existen para evitar errores al recrear
DROP TABLE IF EXISTS pedidos;
DROP TABLE IF EXISTS usuarios;

-- 1. Crear la tabla de Usuarios
CREATE TABLE usuarios (
    id SERIAL PRIMARY KEY,
    nombre VARCHAR(50) NOT NULL,
    email VARCHAR(100) UNIQUE NOT NULL,
    fecha_registro TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

-- 2. Crear la tabla de Pedidos (relación 1 a muchos con Usuarios)
CREATE TABLE pedidos (
    id SERIAL PRIMARY KEY,
    usuario_id INTEGER REFERENCES usuarios(id) ON DELETE CASCADE,
    producto VARCHAR(100) NOT NULL,
    monto NUMERIC(10, 2) NOT NULL,
    fecha_pedido TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

-- 3. Insertar datos de prueba en Usuarios
INSERT INTO usuarios (nombre, email) VALUES 
('Ana Gómez', 'ana@example.com'),
('Carlos Ruiz', 'carlos@example.com'),
('Lucía Pérez', 'lucia@example.com');

-- 4. Insertar datos de prueba en Pedidos
INSERT INTO pedidos (usuario_id, producto, monto) VALUES 
(1, 'Laptop', 1200.50),
(1, 'Mouse inalámbrico', 45.00),
(2, 'Monitor 27 pulgadas', 300.00),
(3, 'Teclado mecánico', 80.00);
